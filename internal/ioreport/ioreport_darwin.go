//go:build darwin

package ioreport

/*
#cgo CFLAGS: -fblocks
#cgo LDFLAGS: -framework CoreFoundation
#include "ioreport_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector is an opt-in collector backed by dynamically loaded libIOReport.dylib.
// It exposes monotonic cumulative energy counters (joules) and non-blocking derived
// average power (watts) between consecutive scrapes, automatically flagging channels
// that appear frozen/restricted under rootless macOS 26/27 sandboxing.
type Collector struct {
	mu           sync.Mutex
	handle       *C.mse_ioreport_handle_t
	initAttempted bool
	prevTime     time.Time
	prevJoules   map[string]float64
}

func NewCollector() *Collector {
	return &Collector{
		prevJoules: make(map[string]float64),
	}
}

func (c *Collector) Name() string         { return "ioreport" }
func (c *Collector) DefaultEnabled() bool { return false }

// Close deterministically releases the underlying libIOReport subscription and dlopen handle.
func (c *Collector) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handle != nil {
		C.mse_ioreport_close(c.handle)
		c.handle = nil
	}
}

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.initAttempted {
		c.initAttempted = true
		c.handle = C.mse_ioreport_open()
	}
	if c.handle == nil {
		return 0, fmt.Errorf("libIOReport unavailable on this host")
	}

	var raw C.mse_ioreport_snapshot_t
	if C.mse_ioreport_sample(c.handle, &raw) != 0 {
		return 0, fmt.Errorf("libIOReport sample failed")
	}

	now := time.Now()
	dt := 0.0
	if !c.prevTime.IsZero() {
		dt = now.Sub(c.prevTime).Seconds()
	}

	data := model.IOReportData{
		Available: true,
		Throttle: model.IOReportThrottleInfo{
			Available:       raw.has_throttle != 0,
			UVWarnInstances: uint64(raw.uv_warn_instances),
			UVWarnActive:    uint64(raw.uv_warn_active),
			CLTMStatesCount: int(raw.cltm_states_count),
			CLTMNonZero:     raw.cltm_non_zero != 0,
		},
	}

	seen := make(map[string]struct{}, int(raw.energy_count))
	for i := range int(raw.energy_count) {
		e := raw.energy[i]
		chName := normalizeChannel(C.GoString(&e.channel[0]))
		if chName == "" {
			continue
		}
		if _, dup := seen[chName]; dup {
			continue
		}
		seen[chName] = struct{}{}

		joules := float64(e.value_joules)
		prev, hasPrev := c.prevJoules[chName]
		c.prevJoules[chName] = joules

		// Only treat channels with non-zero cumulative energy as active
		// (avoids reporting misleading 0 W for channels frozen on rootless macOS 26/27).
		active := joules > 0
		var watts float64
		hasPower := false
		if active && hasPrev && dt > 0.05 && joules >= prev {
			watts = (joules - prev) / dt
			hasPower = true
		}

		// Keep cardinality tight: expose active channels or aggregate-level channels.
		if !active {
			continue
		}

		data.Energy = append(data.Energy, model.IOReportEnergyChannel{
			Subsystem:    inferSubsystem(chName),
			Channel:      chName,
			EnergyJoules: joules,
			PowerWatts:   watts,
			HasPower:     hasPower,
			Active:       active,
		})
	}

	c.prevTime = now
	snap.IOReport = data
	return 0, nil
}

func normalizeChannel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	prev := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prev = false
		} else if !prev {
			b.WriteByte('_')
			prev = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func inferSubsystem(ch string) string {
	switch {
	case strings.Contains(ch, "gpu"):
		return "gpu"
	case strings.Contains(ch, "ane"):
		return "ane"
	case strings.Contains(ch, "dram") || strings.Contains(ch, "dcs"):
		return "dram"
	case strings.Contains(ch, "cpu") || strings.Contains(ch, "ecpu") || strings.Contains(ch, "pcpu") || strings.Contains(ch, "mcpu") || strings.Contains(ch, "pacc"):
		return "cpu"
	default:
		return "other"
	}
}
