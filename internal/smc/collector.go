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
	"unsafe"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

const (
	maxDiscoveredSMCKeys = 8192
	maxFans              = 16
	// Minimum active CPU temperature margin above 40.0 C before treating exact 40.0 C
	// on Apple Silicon CPU Tp*/Te* keys as a power-gated sentinel.
	gatedCPUMinActiveTemp = 45.0
	gatedCPUMinActiveCnt  = 2
)

type discoveredEntry struct {
	meta KeyMeta
	spec KeySpec
}

// Collector reads hardware sensors from AppleSMC using dynamic key discovery
// and a single open/close per scrape. Retries transient discovery failures and
// invalidates stale inventories after repeated read failures.
type Collector struct {
	discoverAll bool

	mu                   sync.Mutex
	discovered           bool
	truncated            bool
	consecutiveReadFails int
	entries              []discoveredEntry
	fanMetas             map[string]KeyMeta
}

// NewCollector creates a clean-room AppleSMC collector.
func NewCollector(discoverAll bool) *Collector {
	return &Collector{
		discoverAll: discoverAll,
		fanMetas:    make(map[string]KeyMeta),
	}
}

func (c *Collector) Name() string         { return "smc" }
func (c *Collector) DefaultEnabled() bool { return true }

func readMeta(conn C.io_connect_t, key string) (KeyMeta, bool) {
	if len(key) != 4 {
		return KeyMeta{}, false
	}
	var ckey [4]C.char
	for i := range 4 {
		ckey[i] = C.char(key[i])
	}
	var cmeta C.mse_smc_key_meta_t
	var smcRes C.uint8_t
	kr := C.mse_smc_read_key_info(conn, &ckey[0], &cmeta, &smcRes)
	if kr != C.KERN_SUCCESS || smcRes != 0 || cmeta.data_size == 0 {
		return KeyMeta{}, false
	}
	return KeyMeta{
		Key:      key,
		DataType: NormalizeType(C.GoString(&cmeta.data_type[0])),
		DataSize: uint32(cmeta.data_size),
	}, true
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

func (c *Collector) ensureDiscovered(ctx context.Context, conn C.io_connect_t, fam platform.Family) error {
	if c.discovered {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var keyCount C.uint32_t
	if kr := C.mse_smc_read_key_count(conn, &keyCount); kr != C.KERN_SUCCESS {
		return fmt.Errorf("failed to read SMC #KEY count (kr=0x%x)", uint32(kr))
	}
	if keyCount == 0 {
		return fmt.Errorf("AppleSMC reported 0 keys; retrying on next scrape")
	}

	total := int(keyCount)
	truncated := false
	if total > maxDiscoveredSMCKeys {
		total = maxDiscoveredSMCKeys
		truncated = true
	}

	seen := make(map[string]struct{}, 256)
	entries := make([]discoveredEntry, 0, 128)
	fanMetas := make(map[string]KeyMeta, 32)

	for i := range total {
		if i&0x3F == 0 && ctx.Err() != nil {
			// Do not latch partial discovery on cancellation.
			return ctx.Err()
		}
		var keyBuf [5]C.char
		if kr := C.mse_smc_read_key_at_index(conn, C.uint32_t(i), &keyBuf[0]); kr != C.KERN_SUCCESS {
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

		// Only inspect metadata for candidate sensor prefixes (T, P, V, I, F).
		switch k[0] {
		case 'F':
			if k == "FNum" || k == "Ftst" || (k[1] >= '0' && k[1] <= '9') {
				if meta, ok := readMeta(conn, k); ok {
					fanMetas[k] = meta
				}
			}
		case 'T', 'P', 'V', 'I':
			meta, ok := readMeta(conn, k)
			if !ok || !IsNumericType(meta.DataType) {
				continue
			}
			if spec, matched := ClassifyKey(meta, fam, c.discoverAll); matched {
				entries = append(entries, discoveredEntry{meta: meta, spec: spec})
			}
		}
	}

	if len(entries) == 0 && len(fanMetas) == 0 {
		// Never latch an empty inventory permanently; keep any prior good inventory intact.
		if len(c.entries) == 0 && len(c.fanMetas) == 0 {
			return fmt.Errorf("AppleSMC discovery yielded 0 usable sensor keys")
		}
		return nil
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].meta.Key < entries[j].meta.Key
	})

	c.entries = entries
	c.fanMetas = fanMetas
	c.truncated = truncated
	c.discovered = true
	return nil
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

	fam := platform.Family(snap.Hardware.Family)
	if err := c.ensureDiscovered(ctx, conn, fam); err != nil {
		return 0, err
	}
	if c.truncated {
		snap.SMCTrunc = true
	}

	var dropped uint64

	// 1. Collect fans with independent fan count and per-field validity.
	c.collectFans(conn, snap, &dropped)

	// 2. Collect discovered temperature/power/voltage/current keys.
	rawReadings := make([]model.Reading, 0, len(c.entries))
	readSuccesses := 0

	for _, e := range c.entries {
		if ctx.Err() != nil {
			return dropped, ctx.Err()
		}
		raw, ok := readRawBytes(conn, e.meta)
		if !ok {
			continue
		}
		readSuccesses++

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
		rawReadings = append(rawReadings, model.Reading{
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

	// If every discovered sensor read failed (e.g. post-wake SMC reset), schedule re-discovery
	// after two consecutive failures while retaining the last known inventory until re-populated.
	if len(c.entries) > 0 && readSuccesses == 0 {
		c.consecutiveReadFails++
		if c.consecutiveReadFails >= 2 {
			c.discovered = false
			c.consecutiveReadFails = 0
		}
		return dropped, fmt.Errorf("all %d AppleSMC sensor reads failed", len(c.entries))
	}
	c.consecutiveReadFails = 0

	filtered, gatedDrops := FilterAppleSiliconGatedCPU(rawReadings, fam.IsAppleSilicon())
	dropped += gatedDrops
	snap.Readings = append(snap.Readings, filtered...)

	return dropped, nil
}

// FilterAppleSiliconGatedCPU drops exact 40.0 C power-gated sentinel values ONLY on
// Apple Silicon CPU Tp*/Te* keys AND only when at least two non-40.0 C CPU core keys
// are clearly warmer (>= 45.0 C), preserving non-CPU sensors (battery/GPU/ambient),
// genuinely cool ~40 C cores, and ambiguous all-40 C states.
func FilterAppleSiliconGatedCPU(readings []model.Reading, isAppleSilicon bool) ([]model.Reading, uint64) {
	if !isAppleSilicon || len(readings) == 0 {
		return readings, 0
	}

	activeCount := 0
	minActiveTemp := 1e9
	for _, r := range readings {
		if isAppleSiliconCPUCoreKey(r) && r.Value != model.GatedTempCelsius {
			activeCount++
			if r.Value < minActiveTemp {
				minActiveTemp = r.Value
			}
		}
	}

	// Only drop exact 40.0 C CPU core keys when active cores prove the die is hot.
	shouldFilter := activeCount >= gatedCPUMinActiveCnt && minActiveTemp >= gatedCPUMinActiveTemp
	if !shouldFilter {
		return readings, 0
	}

	out := make([]model.Reading, 0, len(readings))
	var dropped uint64
	for _, r := range readings {
		if isAppleSiliconCPUCoreKey(r) && r.Value == model.GatedTempCelsius {
			dropped++
			continue
		}
		out = append(out, r)
	}
	return out, dropped
}

func isAppleSiliconCPUCoreKey(r model.Reading) bool {
	if r.Category != model.CategoryTemperature || r.Group != "cpu" || len(r.Key) != 4 || r.Key[0] != 'T' {
		return false
	}
	return r.Key[1] == 'p' || r.Key[1] == 'e'
}

func (c *Collector) collectFans(conn C.io_connect_t, snap *model.Snapshot, dropped *uint64) {
	fnumMeta, ok := c.fanMetas["FNum"]
	if !ok {
		return
	}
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

	if ftstMeta, ok := c.fanMetas["Ftst"]; ok {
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
			if mMeta, exists := c.fanMetas[mKey]; exists {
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
	meta, ok := c.fanMetas[key]
	if !ok {
		return 0, false
	}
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
