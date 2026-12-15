//go:build darwin

package hid

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework IOKit
#include "hid_darwin.h"
*/
import "C"

import (
	"bufio"
	"context"
	"strconv"
	"strings"
	"sync"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector reads Apple Silicon IOHID sensors via a single short-lived
// IOHIDEventSystemClientRef per scrape, automatically short-circuiting on hosts
// with zero HID sensors (such as Intel Macs) to avoid useless WindowServer IPC.
type Collector struct {
	force bool

	mu         sync.Mutex
	probed     bool
	hasSensors bool
}

// NewCollector creates a clean-room IOHID sensor collector.
func NewCollector(force bool) *Collector {
	return &Collector{force: force}
}

func (c *Collector) Name() string         { return "hid" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.probed && !c.hasSensors && !c.force {
		return 0, nil
	}

	raw := C.mse_hid_collect_all()
	defer C.mse_hid_snapshot_free(&raw)

	if !c.probed {
		c.probed = true
		c.hasSensors = int(raw.service_count) > 0
		if !c.hasSensors && !c.force {
			return 0, nil
		}
	}

	var dropped uint64
	parseHIDLines(C.GoString(raw.currents), model.CategoryCurrent, model.UnitAmperes, snap, &dropped)
	parseHIDLines(C.GoString(raw.voltages), model.CategoryVoltage, model.UnitVolts, snap, &dropped)
	parseHIDLines(C.GoString(raw.thermals), model.CategoryTemperature, model.UnitCelsius, snap, &dropped)
	return dropped, nil
}

func parseHIDLines(blob string, cat model.Category, unit model.Unit, snap *model.Snapshot, dropped *uint64) {
	if blob == "" {
		return
	}
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(strings.NewReader(blob))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		idx := strings.LastIndexByte(line, ':')
		if idx <= 0 || idx == len(line)-1 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		val, err := strconv.ParseFloat(strings.TrimSpace(line[idx+1:]), 64)
		if err != nil {
			*dropped++
			continue
		}
		if cat == model.CategoryCurrent && val < 0 {
			val = -val
		}
		if val == 0 {
			// Inactive/zero HID channels are normal on macOS; skip without counting as corrupt drops.
			continue
		}
		if valid, _ := model.ValidateReading(cat, val); !valid {
			*dropped++
			continue
		}

		norm := normalizeHIDName(name)
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}

		snap.Readings = append(snap.Readings, model.Reading{
			Category: cat,
			Source:   "hid",
			Group:    inferHIDGroup(name),
			Sensor:   norm,
			Key:      name,
			Value:    val,
			Unit:     unit,
			LegacyID: name,
		})
	}
}

func normalizeHIDName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	b.Grow(len(s))
	prevUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func inferHIDGroup(name string) string {
	l := strings.ToLower(name)
	switch {
	case strings.Contains(l, "pmu"):
		return "pmu"
	case strings.Contains(l, "battery") || strings.Contains(l, "gas gauge"):
		return "battery"
	case strings.Contains(l, "nand") || strings.Contains(l, "ssd"):
		return "nand"
	case strings.Contains(l, "gpu"):
		return "gpu"
	case strings.Contains(l, "cpu") || strings.Contains(l, "soc"):
		return "cpu"
	case strings.Contains(l, "airport") || strings.Contains(l, "wifi"):
		return "wireless"
	case strings.Contains(l, "airflow") || strings.Contains(l, "ambient"):
		return "ambient"
	default:
		return "other"
	}
}
