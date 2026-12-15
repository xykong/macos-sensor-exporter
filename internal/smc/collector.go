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
)

type discoveredEntry struct {
	meta KeyMeta
	spec KeySpec
}

// Collector reads hardware sensors from AppleSMC using one-time dynamic key discovery
// and a single open/close per scrape. Never calls os.Exit on transient errors.
type Collector struct {
	discoverAll bool

	mu         sync.Mutex
	discovered bool
	entries    []discoveredEntry
	fanMetas   map[string]KeyMeta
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
	if kr != C.KERN_SUCCESS || cval.smc_result != 0 || cval.data_size == 0 {
		return nil, false
	}
	return C.GoBytes(unsafe.Pointer(&cval.bytes[0]), C.int(cval.data_size)), true
}

func (c *Collector) ensureDiscovered(conn C.io_connect_t, fam platform.Family) error {
	if c.discovered {
		return nil
	}

	var keyCount C.uint32_t
	if kr := C.mse_smc_read_key_count(conn, &keyCount); kr != C.KERN_SUCCESS {
		return fmt.Errorf("failed to read SMC #KEY count (kr=0x%x)", uint32(kr))
	}

	total := int(keyCount)
	if total > maxDiscoveredSMCKeys {
		total = maxDiscoveredSMCKeys
	}

	seen := make(map[string]struct{}, 256)
	entries := make([]discoveredEntry, 0, 128)
	fanMetas := make(map[string]KeyMeta, 32)

	for i := range total {
		var keyBuf [5]C.char
		if kr := C.mse_smc_read_key_at_index(conn, C.uint32_t(i), &keyBuf[0]); kr != C.KERN_SUCCESS {
			continue
		}
		k := C.GoString(&keyBuf[0])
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

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].meta.Key < entries[j].meta.Key
	})

	c.entries = entries
	c.fanMetas = fanMetas
	c.discovered = true
	return nil
}

// Collect opens AppleSMC once, reads all discovered sensors and fans, and closes cleanly.
func (c *Collector) Collect(ctx context.Context, snap *model.Snapshot) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var conn C.io_connect_t
	if kr := C.mse_smc_open(&conn); kr != C.KERN_SUCCESS {
		return 0, fmt.Errorf("failed to open AppleSMC (kr=0x%x)", uint32(kr))
	}
	defer C.mse_smc_close(conn)

	fam := platform.Family(snap.Hardware.Family)
	if err := c.ensureDiscovered(conn, fam); err != nil {
		return 0, err
	}

	var dropped uint64

	// 1. Collect fans (always preserving 0 RPM current speed when fan is stopped).
	c.collectFans(conn, snap, &dropped)

	// 2. Collect discovered temperature/power/voltage/current keys.
	// Track gated 40.0 C readings on Apple Silicon CPU cores to avoid polluting active readings.
	var cpuActiveTemps int
	tempReadings := make([]model.Reading, 0, len(c.entries))

	for _, e := range c.entries {
		if ctx.Err() != nil {
			return dropped, ctx.Err()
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
		r := model.Reading{
			Category: e.spec.Category,
			Source:   "smc",
			Group:    e.spec.Group,
			Sensor:   e.spec.Sensor,
			Key:      e.spec.Key,
			Value:    val,
			Unit:     e.spec.Unit,
			LegacyID: e.spec.LegacyID,
		}
		if fam.IsAppleSilicon() && r.Category == model.CategoryTemperature && r.Group == "cpu" && r.Value != model.GatedTempCelsius {
			cpuActiveTemps++
		}
		tempReadings = append(tempReadings, r)
	}

	// Filter out parked/gated 40.0 C Apple Silicon temperature readings when non-gated cores exist.
	for _, r := range tempReadings {
		if fam.IsAppleSilicon() && r.Category == model.CategoryTemperature && r.Value == model.GatedTempCelsius && cpuActiveTemps > 0 {
			dropped++
			continue
		}
		snap.Readings = append(snap.Readings, r)
	}

	return dropped, nil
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
	if err != nil || fanCount == 0 {
		return
	}
	if fanCount > maxFans {
		fanCount = maxFans
	}

	if ftstMeta, ok := c.fanMetas["Ftst"]; ok {
		if fraw, ok := readRawBytes(conn, ftstMeta); ok {
			if v, err := DecodeUint32(ftstMeta.DataType, fraw); err == nil {
				b := v != 0
				snap.FanForce = &b
			}
		}
	}

	for i := range int(fanCount) {
		fr := model.FanReading{Index: i + 1}

		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dAc", i), dropped); ok {
			fr.CurrentRPM = v
		}
		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dMn", i), dropped); ok && v > 0 {
			fr.MinRPM = v
			fr.HasMin = true
		}
		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dMx", i), dropped); ok && v > 0 {
			fr.MaxRPM = v
			fr.HasMax = true
		}
		if v, ok := c.readFanFloat(conn, fmt.Sprintf("F%dTg", i), dropped); ok && v > 0 {
			fr.TargetRPM = v
			fr.HasTarget = true
		}

		// Fan mode: F%dMd on M1-M4/Intel, lowercase F%dmd on M5/M6.
		for _, tpl := range []string{"F%dMd", "F%dmd"} {
			mKey := fmt.Sprintf(tpl, i)
			if mMeta, exists := c.fanMetas[mKey]; exists {
				if mraw, ok := readRawBytes(conn, mMeta); ok {
					if mv, err := DecodeUint32(mMeta.DataType, mraw); err == nil {
						if mv == 0 {
							fr.Mode = "auto"
						} else {
							fr.Mode = "manual"
						}
						break
					}
				}
			}
		}

		snap.Fans = append(snap.Fans, fr)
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
