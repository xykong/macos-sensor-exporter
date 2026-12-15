//go:build darwin

package smc

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "smc_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
	"unsafe"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

const (
	maxDiscoveredSMCKeys = 8192
	// Verified 4-byte AppleSMC fan key format (F0Ac..F9Ac) covers up to 10 fans.
	maxFans = 10

	smcResultKeyNotFound = 0x84

	smcIncompleteInitialBackoff = 15 * time.Second
	smcIncompleteMaxBackoff     = 5 * time.Minute
	smcPeriodicRefreshInterval  = 30 * time.Minute
)

type discoveredEntry struct {
	meta     KeyMeta
	spec     KeySpec
	skipRead bool // true when a known key reported an inapplicable type and awaits short recheck
}

// Collector reads hardware sensors from AppleSMC using dynamic key discovery
// and a single open/close per scrape. Retains the richest last-good inventory,
// retries partial/incomplete scans with bounded backoff, and refreshes periodically
// or after repeated degraded reads.
type Collector struct {
	discoverAll bool

	mu                       sync.Mutex
	discoveryComplete        bool
	truncated                bool
	nextRediscoverAt         time.Time
	incompleteBackoff        time.Duration
	consecutiveDegradedFails int
	hadFans                  bool
	entries                  []discoveredEntry
	fanMetas                 map[string]KeyMeta
	skippedFanKeys           map[string]struct{}
}

// NewCollector creates a clean-room AppleSMC collector.
func NewCollector(discoverAll bool) *Collector {
	return &Collector{
		discoverAll:    discoverAll,
		fanMetas:       make(map[string]KeyMeta),
		skippedFanKeys: make(map[string]struct{}),
	}
}

func (c *Collector) Name() string         { return "smc" }
func (c *Collector) DefaultEnabled() bool { return true }

// isConsumedFanKey reports whether a 4-byte AppleSMC key is an actual fan key consumed by
// collectFans (FNum, Ftst, or F<0-9><Ac|Mn|Mx|Tg|Md|md> — strictly bounded to <= 62 keys).
func isConsumedFanKey(k string) bool {
	if k == "FNum" || k == "Ftst" {
		return true
	}
	if len(k) != 4 || k[0] != 'F' || k[1] < '0' || k[1] > '9' {
		return false
	}
	switch k[2:] {
	case "Ac", "Mn", "Mx", "Tg", "Md", "md":
		return true
	default:
		return false
	}
}

// isValidFanKeyType checks whether the SMC data type is compatible with the consumer for k:
// FNum/Ftst/F*Md/F*md are decoded via DecodeUint32; F*Ac/Mn/Mx/Tg are decoded via DecodeFloat64.
func isValidFanKeyType(k, dataType string) bool {
	t := NormalizeType(dataType)
	if k == "FNum" || k == "Ftst" || (len(k) == 4 && (k[2:] == "Md" || k[2:] == "md")) {
		return t == "ui8" || t == "ui16" || t == "ui32" || t == "flag"
	}
	return IsNumericType(t)
}

// classifyMetaReply separates valid decodable scalar metadata (ok=true), explicitly unsupported
// keys (0x84 kSMCKeyNotFound or non-scalar types on unknown keys -> ok=false, metaErr=false),
// and abnormal SMC/transport/width failures (non-KERN_SUCCESS, non-0x84 SMC status, out-of-bounds
// width >32, scalar width mismatch such as flt with size 1 or 33, or invalid reply on a previously
// known key -> metaErr=true).
func classifyMetaReply(krOK bool, smcRes uint8, dataType string, dataSize uint32, isKnown bool) (ok bool, metaErr bool) {
	if !krOK {
		return false, true
	}
	if smcRes != 0 {
		if smcRes == smcResultKeyNotFound && !isKnown {
			return false, false
		}
		return false, true
	}
	if dataSize == 0 || dataSize > 32 {
		if isKnown || dataSize > 32 {
			return false, true
		}
		return false, false
	}
	wantSize, scalarType := ExpectedScalarWidth(dataType)
	if !scalarType {
		if isKnown {
			return false, true
		}
		return false, false
	}
	if dataSize != wantSize {
		return false, true
	}
	return true, false
}

// readMeta separates kernel/abnormal SMC metadata errors (metaErr=true) from confirmed
// absent or non-scalar keys (metaErr=false, ok=false).
func readMeta(conn C.io_connect_t, key string, isKnown bool) (meta KeyMeta, ok bool, metaErr bool) {
	if len(key) != 4 {
		return KeyMeta{}, false, false
	}
	var ckey [4]C.char
	for i := range 4 {
		ckey[i] = C.char(key[i])
	}
	var cmeta C.mse_smc_key_meta_t
	var smcRes C.uint8_t
	kr := C.mse_smc_read_key_info(conn, &ckey[0], &cmeta, &smcRes)
	dt := NormalizeType(C.GoString(&cmeta.data_type[0]))
	ok, metaErr = classifyMetaReply(kr == C.KERN_SUCCESS, uint8(smcRes), dt, uint32(cmeta.data_size), isKnown)
	if !ok {
		return KeyMeta{}, false, metaErr
	}
	return KeyMeta{
		Key:      key,
		DataType: dt,
		DataSize: uint32(cmeta.data_size),
	}, true, false
}

func readRawBytes(conn C.io_connect_t, meta KeyMeta) ([]byte, bool) {
	if len(meta.Key) != 4 || meta.DataSize == 0 || meta.DataSize > 32 {
		return nil, false
	}
	var ckey [4]C.char
	for i := range 4 {
		ckey[i] = C.char(meta.Key[i])
	}
	var cval C.mse_smc_value_t
	kr := C.mse_smc_read_bytes(conn, &ckey[0], C.uint32_t(meta.DataSize), &cval)
	if kr != C.KERN_SUCCESS || cval.smc_result != 0 || cval.data_size != C.uint32_t(meta.DataSize) {
		return nil, false
	}
	return C.GoBytes(unsafe.Pointer(&cval.bytes[0]), C.int(cval.data_size)), true
}

func (c *Collector) isFanKeyUsableLocked(k string) bool {
	if _, exists := c.fanMetas[k]; !exists {
		return false
	}
	if _, skipped := c.skippedFanKeys[k]; skipped {
		return false
	}
	return true
}

func (c *Collector) hasUsableInventoryLocked() bool {
	for _, e := range c.entries {
		if !e.skipRead {
			return true
		}
	}
	return c.isFanKeyUsableLocked("FNum")
}

func (c *Collector) shouldRunDiscoveryLocked(now time.Time) bool {
	if !c.nextRediscoverAt.IsZero() && now.Before(c.nextRediscoverAt) {
		// Honor scheduled backoff even when inventory is empty (prevents hammering #KEY on every scrape).
		return false
	}
	if !c.hasUsableInventoryLocked() {
		return true
	}
	if c.nextRediscoverAt.IsZero() {
		return !c.discoveryComplete
	}
	return true
}

// applyDiscoveryResultLocked merges a discovery scan into Collector state while
// preserving known keys by identity against incomplete or truncated partial scans.
func (c *Collector) applyDiscoveryResultLocked(
	newEntries []discoveredEntry,
	newFans map[string]KeyMeta,
	truncated bool,
	indexErrors int,
	metaErrors int,
	typeMismatchKeys map[string]struct{},
	now time.Time,
) error {
	// Keep only actually consumed fan keys (FNum, Ftst, F<0-9><Ac|Mn|Mx|Tg|Md|md>) so fanMetas
	// stays strictly bounded (<= 62 entries) even under crafted partial scans.
	filteredFans := make(map[string]KeyMeta, len(newFans))
	for k, v := range newFans {
		if isConsumedFanKey(k) {
			filteredFans[k] = v
		}
	}

	if c.skippedFanKeys == nil {
		c.skippedFanKeys = make(map[string]struct{})
	}
	// Apply explicit type-mismatch isolation BEFORE any early return so even a single-key
	// inventory whose sole key (e.g. TB1T or FNum) switched to an inapplicable scalar type
	// is immediately quarantined from decoding under its old type (R02e, R02f).
	if len(typeMismatchKeys) > 0 {
		for i := range c.entries {
			if _, mismatch := typeMismatchKeys[c.entries[i].meta.Key]; mismatch {
				c.entries[i].skipRead = true
			}
		}
		for k := range typeMismatchKeys {
			if _, exists := c.fanMetas[k]; exists {
				c.skippedFanKeys[k] = struct{}{}
			}
		}
	}
	// Any fan key validly verified in this scan exits type-mismatch quarantine.
	for k := range filteredFans {
		delete(c.skippedFanKeys, k)
	}

	// A truncated scan or any index/metadata transport error is NEVER marked complete.
	complete := !truncated && indexErrors == 0 && metaErrors == 0 && len(newEntries) > 0
	_, newHasFNum := filteredFans["FNum"]

	if len(newEntries) == 0 && !newHasFNum {
		// Preserve any valid fan sub-keys into fanMetas when a prior usable inventory (e.g. FNum)
		// already exists, while never treating fan sub-keys without usable FNum as standalone inventory.
		c.discoveryComplete = false
		c.scheduleIncompleteRetryLocked(now)
		if !c.hasUsableInventoryLocked() {
			return fmt.Errorf("AppleSMC discovery yielded 0 usable sensor keys or FNum (indexErrors=%d metaErrors=%d)", indexErrors, metaErrors)
		}
		if c.fanMetas == nil {
			c.fanMetas = make(map[string]KeyMeta, len(filteredFans))
		}
		for k, v := range filteredFans {
			c.fanMetas[k] = v
		}
		return nil
	}

	mergedTruncated := false
	if complete {
		copied := make([]discoveredEntry, len(newEntries))
		for i, e := range newEntries {
			e.skipRead = false
			copied[i] = e
		}
		sort.Slice(copied, func(i, j int) bool {
			return copied[i].meta.Key < copied[j].meta.Key
		})
		if len(copied) > maxDiscoveredSMCKeys {
			copied = copied[:maxDiscoveredSMCKeys]
			mergedTruncated = true
		}
		c.entries = copied
		c.fanMetas = filteredFans
		clear(c.skippedFanKeys)
	} else {
		// Bounded union-merge by key identity: prefer the most recently observed keys
		// (newEntries) first, then retain prior verified keys up to maxDiscoveredSMCKeys
		// so partial scans never drop known keys or grow retained inventory unboundedly.
		recentByKey := make(map[string]discoveredEntry, len(newEntries))
		for _, e := range newEntries {
			e.skipRead = false
			recentByKey[e.meta.Key] = e
		}
		recent := make([]discoveredEntry, 0, len(recentByKey))
		for _, e := range recentByKey {
			recent = append(recent, e)
		}
		sort.Slice(recent, func(i, j int) bool {
			return recent[i].meta.Key < recent[j].meta.Key
		})

		priorOnly := make([]discoveredEntry, 0, len(c.entries))
		for _, e := range c.entries {
			if _, exists := recentByKey[e.meta.Key]; !exists {
				if _, mismatch := typeMismatchKeys[e.meta.Key]; mismatch {
					// Retain key identity for short recheck without decoding mismatched bytes under old type.
					e.skipRead = true
				}
				priorOnly = append(priorOnly, e)
			}
		}
		sort.Slice(priorOnly, func(i, j int) bool {
			return priorOnly[i].meta.Key < priorOnly[j].meta.Key
		})

		totalUnique := len(recent) + len(priorOnly)
		capLimit := maxDiscoveredSMCKeys
		if totalUnique > capLimit {
			mergedTruncated = true
		}

		merged := make([]discoveredEntry, 0, min(totalUnique, capLimit))
		if len(recent) >= capLimit {
			merged = append(merged, recent[:capLimit]...)
		} else {
			merged = append(merged, recent...)
			rem := capLimit - len(merged)
			if len(priorOnly) > rem {
				priorOnly = priorOnly[:rem]
			}
			merged = append(merged, priorOnly...)
		}
		sort.Slice(merged, func(i, j int) bool {
			return merged[i].meta.Key < merged[j].meta.Key
		})
		c.entries = merged

		if c.fanMetas == nil {
			c.fanMetas = make(map[string]KeyMeta, len(filteredFans))
		}
		for k, v := range filteredFans {
			c.fanMetas[k] = v
		}
	}
	if _, hasFNum := c.fanMetas["FNum"]; hasFNum {
		c.hadFans = true
	}
	c.truncated = truncated || mergedTruncated

	if complete && !mergedTruncated {
		c.discoveryComplete = true
		c.incompleteBackoff = 0
		c.nextRediscoverAt = now.Add(smcPeriodicRefreshInterval)
	} else {
		c.discoveryComplete = false
		c.scheduleIncompleteRetryLocked(now)
	}
	return nil
}

func (c *Collector) scheduleIncompleteRetryLocked(now time.Time) {
	if c.incompleteBackoff == 0 {
		c.incompleteBackoff = smcIncompleteInitialBackoff
	} else {
		c.incompleteBackoff *= 2
		if c.incompleteBackoff > smcIncompleteMaxBackoff {
			c.incompleteBackoff = smcIncompleteMaxBackoff
		}
	}
	c.nextRediscoverAt = now.Add(c.incompleteBackoff)
}

func (c *Collector) ensureDiscovered(ctx context.Context, conn C.io_connect_t, fam platform.Family, now time.Time) error {
	if !c.shouldRunDiscoveryLocked(now) {
		if !c.hasUsableInventoryLocked() {
			return fmt.Errorf("AppleSMC sensor inventory unavailable (next discovery retry in %s)",
				c.nextRediscoverAt.Sub(now).Round(time.Second))
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var keyCount C.uint32_t
	if kr := C.mse_smc_read_key_count(conn, &keyCount); kr != C.KERN_SUCCESS {
		c.discoveryComplete = false
		c.scheduleIncompleteRetryLocked(now)
		if c.hasUsableInventoryLocked() {
			// Retain last-good inventory when a periodic refresh hits a transient #KEY failure.
			return nil
		}
		return fmt.Errorf("failed to read SMC #KEY count (kr=0x%x)", uint32(kr))
	}
	if keyCount == 0 {
		c.discoveryComplete = false
		c.scheduleIncompleteRetryLocked(now)
		if c.hasUsableInventoryLocked() {
			return nil
		}
		return fmt.Errorf("AppleSMC reported 0 keys; retrying on next scrape")
	}

	total := int(keyCount)
	truncated := false
	if total > maxDiscoveredSMCKeys {
		total = maxDiscoveredSMCKeys
		truncated = true
	}

	knownKeys := make(map[string]struct{}, len(c.entries)+len(c.fanMetas))
	for _, e := range c.entries {
		knownKeys[e.meta.Key] = struct{}{}
	}
	for k := range c.fanMetas {
		knownKeys[k] = struct{}{}
	}

	seen := make(map[string]struct{}, 256)
	entries := make([]discoveredEntry, 0, 128)
	fanMetas := make(map[string]KeyMeta, 32)
	typeMismatchKeys := make(map[string]struct{})
	indexErrors := 0
	metaErrors := 0

	for i := range total {
		if i&0x3F == 0 && ctx.Err() != nil {
			// Do not latch partial discovery on cancellation.
			return ctx.Err()
		}
		var keyBuf [5]C.char
		kr := C.mse_smc_read_key_at_index(conn, C.uint32_t(i), &keyBuf[0])
		if kr != C.KERN_SUCCESS {
			if kr != C.kIOReturnNotFound {
				indexErrors++
			}
			continue
		}
		// Copy exact 4 bytes rather than stopping at embedded NULs.
		k := string(C.GoBytes(unsafe.Pointer(&keyBuf[0]), 4))
		if len(k) != 4 {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		_, isKnown := knownKeys[k]

		// Only inspect metadata for candidate sensor prefixes (T, P, V, I) and consumed fan keys.
		// If a previously verified known key reports an inapplicable scalar type (e.g. a known
		// temperature key returning flag/ui16), record metaErrors so the refresh stays incomplete
		// and schedules a short retry instead of dropping the key for 30 minutes (R02e).
		switch k[0] {
		case 'F':
			if isConsumedFanKey(k) {
				meta, ok, mErr := readMeta(conn, k, isKnown)
				if mErr {
					metaErrors++
					continue
				}
				if !ok || !isValidFanKeyType(k, meta.DataType) {
					if isKnown {
						metaErrors++
						typeMismatchKeys[k] = struct{}{}
					}
					continue
				}
				fanMetas[k] = meta
			}
		case 'T', 'P', 'V', 'I':
			meta, ok, mErr := readMeta(conn, k, isKnown)
			if mErr {
				metaErrors++
				continue
			}
			if !ok || !IsNumericType(meta.DataType) {
				if isKnown {
					metaErrors++
					typeMismatchKeys[k] = struct{}{}
				}
				continue
			}
			if spec, matched := ClassifyKey(meta, fam, c.discoverAll); matched {
				entries = append(entries, discoveredEntry{meta: meta, spec: spec})
			} else if isKnown {
				metaErrors++
				typeMismatchKeys[k] = struct{}{}
			}
		}
	}

	return c.applyDiscoveryResultLocked(entries, fanMetas, truncated, indexErrors, metaErrors, typeMismatchKeys, now)
}

// Collect opens AppleSMC once, reads all discovered sensors and fans, and closes cleanly.
func (c *Collector) Collect(ctx context.Context, snap *model.Snapshot) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	var conn C.io_connect_t
	if kr := C.mse_smc_open(&conn); kr != C.KERN_SUCCESS {
		return 0, fmt.Errorf("failed to open AppleSMC (kr=0x%x)", uint32(kr))
	}
	defer C.mse_smc_close(conn)

	now := time.Now()
	fam := platform.Family(snap.Hardware.Family)
	if err := c.ensureDiscovered(ctx, conn, fam, now); err != nil {
		return 0, err
	}
	if !c.hasUsableInventoryLocked() {
		return 0, fmt.Errorf("AppleSMC has no usable sensor or FNum inventory")
	}
	if c.truncated {
		snap.SMCTrunc = true
	}

	var dropped uint64

	// 1. Collect fans with independent fan count and per-field validity.
	c.collectFans(conn, snap, &dropped)

	// 2. Collect discovered temperature/power/voltage/current keys.
	// Physically plausible 40.0 C readings are preserved (never heuristically dropped on
	// mixed-temperature dies); impossible out-of-range/sentinel values are strictly rejected.
	validDecoded := 0
	for _, e := range c.entries {
		if ctx.Err() != nil {
			return dropped, ctx.Err()
		}
		if e.skipRead {
			continue
		}
		raw, ok := readRawBytes(conn, e.meta)
		if !ok {
			continue
		}

		val, err := DecodeFloat64(e.meta.DataType, raw)
		if err != nil {
			dropped++
			continue
		}
		if e.spec.Category == model.CategoryPower || e.spec.Category == model.CategoryCurrent {
			if val < 0 {
				val = -val
			}
		}
		if valid, _ := model.ValidateReading(e.spec.Category, val); !valid {
			dropped++
			continue
		}
		validDecoded++
		snap.Readings = append(snap.Readings, model.Reading{
			Category: e.spec.Category,
			Source:   "smc",
			Group:    e.spec.Group,
			Sensor:   e.spec.Sensor,
			Key:      e.spec.Key,
			Value:    val,
			Unit:     e.spec.Unit,
			LegacyID: e.spec.LegacyID,
		})
	}

	// Detect degraded scrapes (e.g. post-wake SMC reset where >50% of sensors fail or
	// previously-known FNum disappears) and schedule re-discovery after two consecutive misses
	// while retaining last-good inventory until a healthier scan succeeds.
	degraded := (len(c.entries) > 0 && validDecoded*2 < len(c.entries)) || (c.hadFans && !snap.HasFanCount)
	if degraded {
		c.consecutiveDegradedFails++
		if c.consecutiveDegradedFails >= 2 {
			if c.discoveryComplete {
				// Transition from healthy periodic refresh to immediate post-wake recovery scan.
				c.discoveryComplete = false
				c.nextRediscoverAt = time.Time{}
				c.incompleteBackoff = 0
			}
			// Preserve existing incomplete-scan backoff instead of forcing a full rescan every two scrapes.
			c.consecutiveDegradedFails = 0
		}
	} else {
		c.consecutiveDegradedFails = 0
	}

	// Never report success when an SMC scrape produced 0 valid sensor readings AND no readable
	// FNum/fan telemetry (e.g., fan sub-keys without FNum or failed FNum read on a fan-only inventory).
	// Explicitly reading FNum=0 sets snap.HasFanCount=true and remains a valid observation.
	if validDecoded == 0 && !snap.HasFanCount && len(snap.Fans) == 0 {
		return dropped, fmt.Errorf("AppleSMC scrape yielded 0 readable sensor or fan observations (entries=%d)", len(c.entries))
	}

	return dropped, nil
}

func (c *Collector) collectFans(conn C.io_connect_t, snap *model.Snapshot, dropped *uint64) {
	if !c.isFanKeyUsableLocked("FNum") {
		return
	}
	fnumMeta := c.fanMetas["FNum"]
	raw, ok := readRawBytes(conn, fnumMeta)
	if !ok {
		return
	}
	fanCount, err := DecodeUint32(fnumMeta.DataType, raw)
	if err != nil {
		*dropped++
		return
	}

	// Record hardware fan count independently of individual per-fan RPM read outcomes.
	snap.FanCount = int(fanCount)
	snap.HasFanCount = true
	if fanCount == 0 {
		return
	}

	limit := int(fanCount)
	if limit > maxFans {
		limit = maxFans
		snap.SMCTrunc = true
	}

	if c.isFanKeyUsableLocked("Ftst") {
		ftstMeta := c.fanMetas["Ftst"]
		if fraw, ok := readRawBytes(conn, ftstMeta); ok {
			if v, err := DecodeUint32(ftstMeta.DataType, fraw); err == nil {
				b := v != 0
				snap.FanForce = &b
			}
		}
	}

	for i := range limit {
		fr := model.FanReading{Index: i + 1}

		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dAc", i), dropped); ok {
			fr.CurrentRPM = v
			fr.HasCurrent = true
		}
		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dMn", i), dropped); ok {
			fr.MinRPM = v
			fr.HasMin = true
		}
		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dMx", i), dropped); ok {
			fr.MaxRPM = v
			fr.HasMax = true
		}
		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dTg", i), dropped); ok {
			fr.TargetRPM = v
			fr.HasTarget = true
		}

		// Fan mode: F%dMd on M1-M4/Intel, lowercase F%dmd on M5/M6.
		// Map only documented values (0=auto, 1=manual); omit unknown codes.
		for _, tpl := range []string{"F%dMd", "F%dmd"} {
			mKey := fmt.Sprintf(tpl, i)
			if c.isFanKeyUsableLocked(mKey) {
				mMeta := c.fanMetas[mKey]
				if mraw, ok := readRawBytes(conn, mMeta); ok {
					if mv, err := DecodeUint32(mMeta.DataType, mraw); err == nil {
						if mode, valid := decodeFanMode(mv); valid {
							fr.Mode = mode
						}
						break
					}
				}
			}
		}

		if fr.HasCurrent || fr.HasMin || fr.HasMax || fr.HasTarget || fr.Mode != "" {
			snap.Fans = append(snap.Fans, fr)
		}
	}
}

func decodeFanMode(v uint32) (string, bool) {
	switch v {
	case 0:
		return "auto", true
	case 1:
		return "manual", true
	default:
		return "", false
	}
}

func (c *Collector) readFanFloat(conn C.io_connect_t, key string, dropped *uint64) (float64, bool) {
	if !c.isFanKeyUsableLocked(key) {
		return 0, false
	}
	meta := c.fanMetas[key]
	raw, ok := readRawBytes(conn, meta)
	if !ok {
		return 0, false
	}
	v, err := DecodeFloat64(meta.DataType, raw)
	if err != nil {
		*dropped++
		return 0, false
	}
	if valid, _ := model.ValidateReading(model.CategoryFan, v); !valid {
		*dropped++
		return 0, false
	}
	return v, true
}

func validateSMCReplySize(outSize uintptr, smcResult uint8, requestedDataSize uint32, isReadBytes bool) bool {
	var flag C.int
	if isReadBytes {
		flag = 1
	}
	return C.mse_smc_validate_reply_size(C.size_t(outSize), C.uint8_t(smcResult), C.uint32_t(requestedDataSize), flag) != 0
}
