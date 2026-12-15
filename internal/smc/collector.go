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

// RawDevice abstracts the low-level AppleSMC C calls so Collector discovery, quarantine,
// and scrape logic can be deterministically replayed end-to-end in unit and HTTP tests
// without altering production CGo behavior.
type RawDevice interface {
	Open() (conn uint32, kr uint32)
	Close(conn uint32)
	ReadKeyCount(conn uint32) (count uint32, kr uint32)
	ReadKeyAtIndex(conn uint32, index uint32) (key string, notFound bool, krOK bool)
	ReadKeyInfo(conn uint32, key string) (dataType string, dataSize uint32, smcRes uint8, krOK bool)
	ReadBytes(conn uint32, key string, dataSize uint32) ([]byte, bool)
}

type cgoDevice struct{}

func (cgoDevice) Open() (uint32, uint32) {
	var conn C.io_connect_t
	kr := C.mse_smc_open(&conn)
	return uint32(conn), uint32(kr)
}

func (cgoDevice) Close(conn uint32) {
	C.mse_smc_close(C.io_connect_t(conn))
}

func (cgoDevice) ReadKeyCount(conn uint32) (uint32, uint32) {
	var keyCount C.uint32_t
	kr := C.mse_smc_read_key_count(C.io_connect_t(conn), &keyCount)
	return uint32(keyCount), uint32(kr)
}

func (cgoDevice) ReadKeyAtIndex(conn uint32, index uint32) (string, bool, bool) {
	var keyBuf [5]C.char
	kr := C.mse_smc_read_key_at_index(C.io_connect_t(conn), C.uint32_t(index), &keyBuf[0])
	if kr != C.KERN_SUCCESS {
		return "", kr == C.kIOReturnNotFound, false
	}
	// Copy exact 4 bytes rather than stopping at embedded NULs.
	return string(C.GoBytes(unsafe.Pointer(&keyBuf[0]), 4)), false, true
}

func (cgoDevice) ReadKeyInfo(conn uint32, key string) (string, uint32, uint8, bool) {
	if len(key) != 4 {
		return "", 0, 0, false
	}
	var ckey [4]C.char
	for i := range 4 {
		ckey[i] = C.char(key[i])
	}
	var cmeta C.mse_smc_key_meta_t
	var smcRes C.uint8_t
	kr := C.mse_smc_read_key_info(C.io_connect_t(conn), &ckey[0], &cmeta, &smcRes)
	if kr != C.KERN_SUCCESS {
		return "", 0, uint8(smcRes), false
	}
	return NormalizeType(C.GoString(&cmeta.data_type[0])), uint32(cmeta.data_size), uint8(smcRes), true
}

func (cgoDevice) ReadBytes(conn uint32, key string, dataSize uint32) ([]byte, bool) {
	if len(key) != 4 || dataSize == 0 || dataSize > 32 {
		return nil, false
	}
	var ckey [4]C.char
	for i := range 4 {
		ckey[i] = C.char(key[i])
	}
	var cval C.mse_smc_value_t
	kr := C.mse_smc_read_bytes(C.io_connect_t(conn), &ckey[0], C.uint32_t(dataSize), &cval)
	if kr != C.KERN_SUCCESS || cval.smc_result != 0 || cval.data_size != C.uint32_t(dataSize) {
		return nil, false
	}
	return C.GoBytes(unsafe.Pointer(&cval.bytes[0]), C.int(cval.data_size)), true
}

// Collector reads hardware sensors from AppleSMC using dynamic key discovery
// and a single open/close per scrape. Retains the richest last-good inventory,
// retries partial/incomplete scans with bounded backoff, and refreshes periodically
// or after repeated degraded reads.
type Collector struct {
	discoverAll bool
	dev         RawDevice
	nowFn       func() time.Time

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
	return NewCollectorWithDevice(discoverAll, nil, nil)
}

// NewCollectorWithDevice creates an AppleSMC collector using an injected RawDevice and clock
// (nil defaults to the native CGo AppleSMC implementation and time.Now).
func NewCollectorWithDevice(discoverAll bool, dev RawDevice, nowFn func() time.Time) *Collector {
	return &Collector{
		discoverAll:    discoverAll,
		dev:            dev,
		nowFn:          nowFn,
		fanMetas:       make(map[string]KeyMeta),
		skippedFanKeys: make(map[string]struct{}),
	}
}

func (c *Collector) device() RawDevice {
	if c.dev != nil {
		return c.dev
	}
	return cgoDevice{}
}

func (c *Collector) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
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

type metaStatus uint8

const (
	// metaOK indicates valid scalar metadata matching ExpectedScalarWidth.
	metaOK metaStatus = iota
	// metaIgnored indicates a confirmed absent (0x84) or non-scalar/zero-size unknown key.
	metaIgnored
	// metaTransportErr indicates a kernel/IOKit transport failure or abnormal SMC status code;
	// keep prior cached key intact and schedule a short retry without quarantining.
	metaTransportErr
	// metaTypeMismatch indicates a successful kernel + SMC reply (krOK && smcRes==0) whose
	// reported type or byte width is incompatible (non-scalar on a known key, invalid width,
	// or scalar width mismatch). Known keys entering this state MUST be quarantined in
	// typeMismatchKeys so same-width raw bytes are never misdecoded under the old type (R02h).
	metaTypeMismatch
)

// classifyMetaStatus separates valid decodable scalar metadata (metaOK), confirmed absent or
// non-scalar unknown keys (metaIgnored), transient kernel/SMC transport errors (metaTransportErr),
// and explicit incompatible type/width replies on a successful metadata read (metaTypeMismatch).
func classifyMetaStatus(krOK bool, smcRes uint8, dataType string, dataSize uint32, isKnown bool) metaStatus {
	if !krOK {
		return metaTransportErr
	}
	if smcRes != 0 {
		if smcRes == smcResultKeyNotFound && !isKnown {
			return metaIgnored
		}
		return metaTransportErr
	}
	if dataSize == 0 || dataSize > 32 {
		if isKnown || dataSize > 32 {
			return metaTypeMismatch
		}
		return metaIgnored
	}
	wantSize, scalarType := ExpectedScalarWidth(dataType)
	if !scalarType {
		if isKnown {
			return metaTypeMismatch
		}
		return metaIgnored
	}
	if dataSize != wantSize {
		return metaTypeMismatch
	}
	return metaOK
}

// classifyMetaReply preserves the (ok, metaErr) summary view over classifyMetaStatus.
func classifyMetaReply(krOK bool, smcRes uint8, dataType string, dataSize uint32, isKnown bool) (ok bool, metaErr bool) {
	switch classifyMetaStatus(krOK, smcRes, dataType, dataSize, isKnown) {
	case metaOK:
		return true, false
	case metaIgnored:
		return false, false
	default:
		return false, true
	}
}

// readMeta reads and classifies AppleSMC key metadata, distinguishing transient transport
// failures (metaTransportErr) from successful replies carrying an incompatible type/width
// (metaTypeMismatch) so known keys cannot be misdecoded on same-width non-scalar transitions (R02h).
func (c *Collector) readMeta(conn uint32, key string, isKnown bool) (KeyMeta, metaStatus) {
	if len(key) != 4 {
		return KeyMeta{}, metaIgnored
	}
	dt, dataSize, smcRes, krOK := c.device().ReadKeyInfo(conn, key)
	dt = NormalizeType(dt)
	status := classifyMetaStatus(krOK, smcRes, dt, dataSize, isKnown)
	if status != metaOK {
		return KeyMeta{}, status
	}
	return KeyMeta{
		Key:      key,
		DataType: dt,
		DataSize: dataSize,
	}, metaOK
}

func (c *Collector) readRawBytes(conn uint32, meta KeyMeta) ([]byte, bool) {
	if len(meta.Key) != 4 || meta.DataSize == 0 || meta.DataSize > 32 {
		return nil, false
	}
	return c.device().ReadBytes(conn, meta.Key, meta.DataSize)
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
	// stays strictly bounded (<= 62 entries) even under crafted partial scans. Explicit
	// typeMismatchKeys always take precedence over filteredFans.
	filteredFans := make(map[string]KeyMeta, len(newFans))
	for k, v := range newFans {
		if !isConsumedFanKey(k) {
			continue
		}
		if _, mismatch := typeMismatchKeys[k]; mismatch {
			continue
		}
		filteredFans[k] = v
	}

	if c.fanMetas == nil {
		c.fanMetas = make(map[string]KeyMeta, len(filteredFans))
	}
	if c.skippedFanKeys == nil {
		c.skippedFanKeys = make(map[string]struct{})
	}
	// Apply explicit type-mismatch isolation BEFORE any early return so even a single-key
	// inventory whose sole key (e.g. TB1T or FNum) switched to an incompatible type
	// is immediately quarantined from decoding under its old type (R02e, R02f, R02h).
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

	// A truncated scan or any index/metadata/type-mismatch error is NEVER marked complete.
	complete := !truncated && indexErrors == 0 && metaErrors == 0 && len(typeMismatchKeys) == 0 && len(newEntries) > 0
	_, newHasFNum := filteredFans["FNum"]

	if len(newEntries) == 0 && !newHasFNum {
		// Merge freshly verified consumed fan sub-keys (and clear their quarantine) BEFORE
		// evaluating hasUsableInventoryLocked so verified type updates (e.g. F0Ac fpe2 -> ui16)
		// are never dropped when FNum is temporarily quarantined (R02g).
		// Fan sub-keys alone still fail hasUsableInventoryLocked() and collectFans without FNum.
		for k, v := range filteredFans {
			c.fanMetas[k] = v
			delete(c.skippedFanKeys, k)
		}
		c.discoveryComplete = false
		c.scheduleIncompleteRetryLocked(now)
		if !c.hasUsableInventoryLocked() {
			return fmt.Errorf("AppleSMC discovery yielded 0 usable sensor keys or FNum (indexErrors=%d metaErrors=%d)", indexErrors, metaErrors)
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
			if _, mismatch := typeMismatchKeys[e.meta.Key]; mismatch {
				continue
			}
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

		for k, v := range filteredFans {
			c.fanMetas[k] = v
			delete(c.skippedFanKeys, k)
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

func (c *Collector) ensureDiscovered(ctx context.Context, conn uint32, fam platform.Family, now time.Time) error {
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

	dev := c.device()
	keyCount, kr := dev.ReadKeyCount(conn)
	if kr != uint32(C.KERN_SUCCESS) {
		c.discoveryComplete = false
		c.scheduleIncompleteRetryLocked(now)
		if c.hasUsableInventoryLocked() {
			// Retain last-good inventory when a periodic refresh hits a transient #KEY failure.
			return nil
		}
		return fmt.Errorf("failed to read SMC #KEY count (kr=0x%x)", kr)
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
		k, notFound, krOK := dev.ReadKeyAtIndex(conn, uint32(i))
		if !krOK {
			if !notFound {
				indexErrors++
			}
			continue
		}
		if len(k) != 4 {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		_, isKnown := knownKeys[k]

		// Only inspect metadata for candidate sensor prefixes (T, P, V, I) and consumed fan keys.
		// Distinguish transient transport/SMC status errors (metaTransportErr: keep last-good key
		// and retry shortly) from successful replies reporting an incompatible/non-scalar type or
		// width (metaTypeMismatch / inapplicable scalar type: quarantine known key in
		// typeMismatchKeys so same-width bytes are never decoded under the old type, R02e/R02f/R02h).
		switch k[0] {
		case 'F':
			if isConsumedFanKey(k) {
				meta, status := c.readMeta(conn, k, isKnown)
				switch status {
				case metaTransportErr:
					metaErrors++
					continue
				case metaTypeMismatch:
					metaErrors++
					if isKnown {
						typeMismatchKeys[k] = struct{}{}
					}
					continue
				case metaIgnored:
					continue
				}
				if !isValidFanKeyType(k, meta.DataType) {
					if isKnown {
						metaErrors++
						typeMismatchKeys[k] = struct{}{}
					}
					continue
				}
				fanMetas[k] = meta
			}
		case 'T', 'P', 'V', 'I':
			meta, status := c.readMeta(conn, k, isKnown)
			switch status {
			case metaTransportErr:
				metaErrors++
				continue
			case metaTypeMismatch:
				metaErrors++
				if isKnown {
					typeMismatchKeys[k] = struct{}{}
				}
				continue
			case metaIgnored:
				continue
			}
			if !IsNumericType(meta.DataType) {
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

	dev := c.device()
	conn, kr := dev.Open()
	if kr != uint32(C.KERN_SUCCESS) {
		return 0, fmt.Errorf("failed to open AppleSMC (kr=0x%x)", kr)
	}
	defer dev.Close(conn)

	now := c.now()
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
		raw, ok := c.readRawBytes(conn, e.meta)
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

func (c *Collector) collectFans(conn uint32, snap *model.Snapshot, dropped *uint64) {
	if !c.isFanKeyUsableLocked("FNum") {
		return
	}
	fnumMeta := c.fanMetas["FNum"]
	raw, ok := c.readRawBytes(conn, fnumMeta)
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
		if fraw, ok := c.readRawBytes(conn, ftstMeta); ok {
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
				if mraw, ok := c.readRawBytes(conn, mMeta); ok {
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

func (c *Collector) readFanFloat(conn uint32, key string, dropped *uint64) (float64, bool) {
	if !c.isFanKeyUsableLocked(key) {
		return 0, false
	}
	meta := c.fanMetas[key]
	raw, ok := c.readRawBytes(conn, meta)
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
