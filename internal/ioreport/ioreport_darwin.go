//go:build darwin

package ioreport

/*
#cgo CFLAGS: -fblocks
#cgo LDFLAGS: -framework CoreFoundation
#include <stdlib.h>
#include "ioreport_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

const (
	ioreportInitialBackoff = 15 * time.Second
	ioreportMaxBackoff     = 5 * time.Minute
	ioreportMinPowerDtSec  = 0.05
	ioreportMaxPowerDtSec  = 300.0
	ioreportStaleExpiry    = 10 * time.Minute
)

type channelBaseline struct {
	ts     time.Time
	joules float64
	unit   string
}

type rawEnergySample struct {
	subgroup string
	channel  string
	unit     string
	joules   float64
}

type rawThrottleSample struct {
	hasUVWarnInstances bool
	hasUVWarnActive    bool
	hasCLTM            bool
	uvWarnInstances    uint64
	uvWarnActive       uint64
	cltmStatesCount    int
	cltmThrottledTicks uint64
}

// Collector is an opt-in collector backed by dynamically loaded libIOReport.dylib.
// It tracks per-channel monotonic baselines for accurate interval power calculation,
// retries transient open/sample failures with backoff, recreates broken subscriptions
// cleanly, and guards Close() against concurrent or late initialization.
type Collector struct {
	mu                     sync.Mutex
	closed                 bool
	handle                 *C.mse_ioreport_handle_t
	nextRetryAt            time.Time
	retryBackoff           time.Duration
	consecutiveSampleFails int

	baselines     map[string]channelBaseline
	hasPrevCLTM   bool
	prevCLTMTicks uint64
}

func NewCollector() *Collector {
	return &Collector{
		baselines: make(map[string]channelBaseline),
	}
}

func (c *Collector) Name() string         { return "ioreport" }
func (c *Collector) DefaultEnabled() bool { return false }

// Close deterministically releases the underlying libIOReport subscription and dlopen handle
// and prevents any subsequent Collect call from opening a new handle.
func (c *Collector) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.resetHandleLocked()
}

func (c *Collector) resetHandleLocked() {
	if c.handle != nil {
		C.mse_ioreport_close(c.handle)
		c.handle = nil
	}
	clear(c.baselines)
	c.hasPrevCLTM = false
	c.prevCLTMTicks = 0
}

func (c *Collector) Collect(ctx context.Context, snap *model.Snapshot) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return 0, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	now := time.Now()
	if c.handle == nil {
		if !c.nextRetryAt.IsZero() && now.Before(c.nextRetryAt) {
			return 0, fmt.Errorf("libIOReport unavailable (next retry in %s)", time.Until(c.nextRetryAt).Round(time.Second))
		}
		h := C.mse_ioreport_open()
		if h == nil {
			if c.retryBackoff == 0 {
				c.retryBackoff = ioreportInitialBackoff
			} else {
				c.retryBackoff *= 2
				if c.retryBackoff > ioreportMaxBackoff {
					c.retryBackoff = ioreportMaxBackoff
				}
			}
			c.nextRetryAt = now.Add(c.retryBackoff)
			return 0, fmt.Errorf("libIOReport unavailable on this host")
		}
		c.handle = h
		c.retryBackoff = 0
		c.nextRetryAt = time.Time{}
		c.consecutiveSampleFails = 0
		clear(c.baselines)
		c.hasPrevCLTM = false
	}

	var raw C.mse_ioreport_snapshot_t
	if C.mse_ioreport_sample(c.handle, &raw) != 0 {
		c.consecutiveSampleFails++
		if c.consecutiveSampleFails >= 2 {
			// Recreate broken subscription with a fresh baseline on next attempt.
			c.resetHandleLocked()
			c.consecutiveSampleFails = 0
			c.nextRetryAt = now.Add(5 * time.Second)
		}
		return 0, fmt.Errorf("libIOReport sample failed")
	}
	c.consecutiveSampleFails = 0

	n := int(raw.energy_count)
	samples := make([]rawEnergySample, 0, n)
	for i := range n {
		e := raw.energy[i]
		samples = append(samples, rawEnergySample{
			subgroup: C.GoString(&e.subgroup[0]),
			channel:  C.GoString(&e.channel[0]),
			unit:     C.GoString(&e.unit[0]),
			joules:   float64(e.value_joules),
		})
	}

	th := rawThrottleSample{
		hasUVWarnInstances: raw.has_uv_warn_instances != 0,
		hasUVWarnActive:    raw.has_uv_warn_active != 0,
		hasCLTM:            raw.has_cltm != 0,
		uvWarnInstances:    uint64(raw.uv_warn_instances),
		uvWarnActive:       uint64(raw.uv_warn_active),
		cltmStatesCount:    int(raw.cltm_states_count),
		cltmThrottledTicks: uint64(raw.cltm_throttled_ticks),
	}

	snap.IOReport = c.processSampleLocked(now, samples, th, uint64(raw.energy_overflow))
	return 0, nil
}

// processSampleLocked updates per-channel baselines, expires stale channels,
// computes interval power and interval CLTM activity, and disambiguates colliding names.
func (c *Collector) processSampleLocked(
	now time.Time,
	samples []rawEnergySample,
	th rawThrottleSample,
	overflowCount uint64,
) model.IOReportData {
	// Expire stale per-channel baselines so disappeared channels do not leak memory.
	for id, prev := range c.baselines {
		if now.Sub(prev.ts) > ioreportStaleExpiry {
			delete(c.baselines, id)
		}
	}

	throttle := model.IOReportThrottleInfo{
		Available:          th.hasUVWarnInstances || th.hasUVWarnActive || th.hasCLTM,
		HasUVWarnInstances: th.hasUVWarnInstances,
		HasUVWarnActive:    th.hasUVWarnActive,
		HasCLTM:            th.hasCLTM,
		UVWarnInstances:    th.uvWarnInstances,
		UVWarnActive:       th.uvWarnActive,
		CLTMStatesCount:    th.cltmStatesCount,
		CLTMThrottledTicks: th.cltmThrottledTicks,
	}
	if th.hasCLTM {
		if c.hasPrevCLTM && th.cltmThrottledTicks >= c.prevCLTMTicks {
			throttle.HasCLTMInterval = true
			throttle.CLTMIntervalActive = th.cltmThrottledTicks > c.prevCLTMTicks
		}
		c.prevCLTMTicks = th.cltmThrottledTicks
		c.hasPrevCLTM = true
	}

	// Build stable raw IDs and count normalized (subsystem, channel) collisions.
	type prepared struct {
		rawID     string
		subsystem string
		normName  string
		unit      string
		joules    float64
	}
	type labelPair struct {
		subsystem string
		normName  string
	}

	seenRawID := make(map[string]struct{}, len(samples))
	prep := make([]prepared, 0, len(samples))
	pairCounts := make(map[labelPair]int, len(samples))

	for _, s := range samples {
		if s.joules <= 0 {
			continue
		}
		normName := normalizeChannel(s.channel)
		if normName == "" {
			continue
		}
		rawID := s.subgroup + "|" + s.channel + "|" + s.unit
		if _, dup := seenRawID[rawID]; dup {
			continue
		}
		seenRawID[rawID] = struct{}{}

		subsys := inferSubsystem(normName)
		prep = append(prep, prepared{
			rawID:     rawID,
			subsystem: subsys,
			normName:  normName,
			unit:      s.unit,
			joules:    s.joules,
		})
		pairCounts[labelPair{subsystem: subsys, normName: normName}]++
	}

	sort.Slice(prep, func(i, j int) bool {
		return prep[i].rawID < prep[j].rawID
	})

	data := model.IOReportData{
		Available:     true,
		Throttle:      throttle,
		OverflowCount: overflowCount,
	}

	for _, p := range prep {
		chLabel := p.normName
		if pairCounts[labelPair{subsystem: p.subsystem, normName: p.normName}] > 1 {
			h := fnv.New32a()
			_, _ = h.Write([]byte(p.rawID))
			chLabel = fmt.Sprintf("%s_%08x", p.normName, h.Sum32())
		}

		prev, hasPrev := c.baselines[p.rawID]
		c.baselines[p.rawID] = channelBaseline{
			ts:     now,
			joules: p.joules,
			unit:   p.unit,
		}

		var watts float64
		hasPower := false
		if hasPrev && prev.unit == p.unit && p.joules >= prev.joules {
			dt := now.Sub(prev.ts).Seconds()
			if dt >= ioreportMinPowerDtSec && dt <= ioreportMaxPowerDtSec {
				watts = (p.joules - prev.joules) / dt
				hasPower = true
			}
		}

		data.Energy = append(data.Energy, model.IOReportEnergyChannel{
			Subsystem:    p.subsystem,
			Channel:      chLabel,
			EnergyJoules: p.joules,
			PowerWatts:   watts,
			HasPower:     hasPower,
			Active:       true,
		})
	}

	return data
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

type rawBudgetItem struct {
	subgroup string
	channel  string
	unit     string
	raw      int64
}

func replayCBudget(items []rawBudgetItem) (channels []string, overflow uint64) {
	var snap C.mse_ioreport_snapshot_t
	var nonAgg C.int
	for _, it := range items {
		csg := C.CString(it.subgroup)
		cch := C.CString(it.channel)
		cun := C.CString(it.unit)
		C.mse_ioreport_append_energy_record(&snap, &nonAgg, csg, cch, cun, C.int64_t(it.raw))
		C.free(unsafe.Pointer(csg))
		C.free(unsafe.Pointer(cch))
		C.free(unsafe.Pointer(cun))
	}
	for i := range int(snap.energy_count) {
		channels = append(channels, C.GoString(&snap.energy[i].channel[0]))
	}
	return channels, uint64(snap.energy_overflow)
}
