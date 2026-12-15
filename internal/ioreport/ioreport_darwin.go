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
	driverID      uint64
	channelID     uint64
	idHash        uint64
	nameTruncated bool
	subgroup      string
	channel       string
	unit          string
	joules        float64
}

type rawThrottleSample struct {
	hasUVWarnInstances bool
	hasUVWarnActive    bool
	hasCLTM            bool
	uvWarnInstances    uint64
	uvWarnActive       uint64
	cltmStatesCount    int
	cltmClampStates    int
	cltmLayoutHash     uint64
	cltmThrottledTicks uint64
}

type labelPair struct {
	subsystem string
	normName  string
}

// Collector is an opt-in collector backed by dynamically loaded libIOReport.dylib.
// It tracks per-channel baselines by stable source ID, invalidates baselines on
// zero resets, retries partial/missing group subscriptions independently, verifies
// GPU_CLTM state names (excluding OFF/NO_CLTM), and guards Close() deterministically.
type Collector struct {
	mu               sync.Mutex
	closed           bool
	handle           *C.mse_ioreport_handle_t
	nextRetryAt      time.Time
	retryBackoff     time.Duration
	nextMissingTryAt time.Time
	missingBackoff   time.Duration

	energyConsecFails int
	gpuConsecFails    int

	baselines      map[uint64]channelBaseline
	pairOwners     map[labelPair]uint64 // first observed idHash for (subsystem, normName)
	collidingPairs map[labelPair]struct{}
	hasPrevCLTM    bool
	prevCLTMLayout uint64
	prevCLTMTicks  uint64
}

func NewCollector() *Collector {
	return &Collector{
		baselines:      make(map[uint64]channelBaseline),
		pairOwners:     make(map[labelPair]uint64),
		collidingPairs: make(map[labelPair]struct{}),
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
	c.prevCLTMLayout = 0
	c.prevCLTMTicks = 0
	c.energyConsecFails = 0
	c.gpuConsecFails = 0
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

	if c.handle == nil {
		nowCheck := time.Now()
		if !c.nextRetryAt.IsZero() && nowCheck.Before(c.nextRetryAt) {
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
			c.nextRetryAt = time.Now().Add(c.retryBackoff)
			return 0, fmt.Errorf("libIOReport unavailable on this host")
		}
		c.handle = h
		c.retryBackoff = 0
		c.nextRetryAt = time.Time{}
		c.missingBackoff = 0
		c.nextMissingTryAt = time.Time{}
		clear(c.baselines)
		c.hasPrevCLTM = false
	} else if !c.nextMissingTryAt.IsZero() && !time.Now().Before(c.nextMissingTryAt) {
		// Retry initializing any previously missing sibling group (e.g. Energy Model or GPU Stats).
		C.mse_ioreport_try_init_missing(c.handle)
	}

	// Capture sample timestamp AFTER open/subscription setup so initial dlopen latency
	// never biases the first derived power interval.
	raw := new(C.mse_ioreport_snapshot_t)
	rc := C.mse_ioreport_sample(c.handle, raw)
	sampleTime := time.Now()

	// Schedule bounded retry if either group is still unsubscribed (partial open recovery).
	if raw.energy_subscribed == 0 || raw.gpu_subscribed == 0 {
		if c.missingBackoff == 0 {
			c.missingBackoff = ioreportInitialBackoff
		} else {
			c.missingBackoff *= 2
			if c.missingBackoff > ioreportMaxBackoff {
				c.missingBackoff = ioreportMaxBackoff
			}
		}
		c.nextMissingTryAt = sampleTime.Add(c.missingBackoff)
	} else {
		c.missingBackoff = 0
		c.nextMissingTryAt = time.Time{}
	}

	if rc != 0 {
		c.energyConsecFails++
		c.gpuConsecFails++
		c.hasPrevCLTM = false
		if c.energyConsecFails >= 2 && c.gpuConsecFails >= 2 {
			c.resetHandleLocked()
			c.nextRetryAt = sampleTime.Add(5 * time.Second)
		}
		return 0, fmt.Errorf("libIOReport sample failed")
	}

	// Track per-group failures independently so a broken sibling recovers without discarding valid data.
	if raw.energy_subscribed != 0 && raw.energy_sample_ok == 0 {
		c.energyConsecFails++
		if c.energyConsecFails >= 2 {
			C.mse_ioreport_reopen_energy(c.handle)
			clear(c.baselines)
			c.energyConsecFails = 0
		}
	} else if raw.energy_sample_ok != 0 {
		c.energyConsecFails = 0
	}

	if raw.gpu_subscribed != 0 && raw.gpu_sample_ok == 0 {
		c.gpuConsecFails++
		c.hasPrevCLTM = false
		if c.gpuConsecFails >= 2 {
			C.mse_ioreport_reopen_gpu(c.handle)
			c.gpuConsecFails = 0
		}
	} else if raw.gpu_sample_ok != 0 {
		c.gpuConsecFails = 0
	}

	var samples []rawEnergySample
	if raw.energy_sample_ok != 0 {
		n := int(raw.energy_count)
		samples = make([]rawEnergySample, 0, n)
		for i := range n {
			e := raw.energy[i]
			samples = append(samples, rawEnergySample{
				driverID:      uint64(e.driver_id),
				channelID:     uint64(e.channel_id),
				idHash:        uint64(e.id_hash),
				nameTruncated: e.name_truncated != 0,
				subgroup:      C.GoString(&e.subgroup[0]),
				channel:       C.GoString(&e.channel[0]),
				unit:          C.GoString(&e.unit[0]),
				joules:        float64(e.value_joules),
			})
		}
	}

	var resetHashes []uint64
	if raw.reset_count > 0 {
		rn := int(raw.reset_count)
		resetHashes = make([]uint64, rn)
		for i := range rn {
			resetHashes[i] = uint64(raw.reset_hashes[i])
		}
	}

	var th rawThrottleSample
	if raw.gpu_sample_ok != 0 {
		th = rawThrottleSample{
			hasUVWarnInstances: raw.has_uv_warn_instances != 0,
			hasUVWarnActive:    raw.has_uv_warn_active != 0,
			hasCLTM:            raw.has_cltm != 0,
			uvWarnInstances:    uint64(raw.uv_warn_instances),
			uvWarnActive:       uint64(raw.uv_warn_active),
			cltmStatesCount:    int(raw.cltm_states_count),
			cltmClampStates:    int(raw.cltm_clamp_states),
			cltmLayoutHash:     uint64(raw.cltm_layout_hash),
			cltmThrottledTicks: uint64(raw.cltm_throttled_ticks),
		}
	}

	snap.IOReport = c.processSampleLocked(sampleTime, samples, resetHashes, th, uint64(raw.energy_overflow))
	return 0, nil
}

// processSampleLocked updates per-channel baselines, invalidates zero-reset baselines,
// expires stale channels, computes interval power and verified-clamp CLTM activity,
// and maintains stable collision disambiguation across alternating scrapes.
func (c *Collector) processSampleLocked(
	now time.Time,
	samples []rawEnergySample,
	resetHashes []uint64,
	th rawThrottleSample,
	overflowCount uint64,
) model.IOReportData {
	// Invalidate baselines for channels observed at 0 so resets never bridge power across 0.
	for _, h := range resetHashes {
		delete(c.baselines, h)
	}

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
		CLTMClampStates:    th.cltmClampStates,
		CLTMThrottledTicks: th.cltmThrottledTicks,
	}
	if th.hasCLTM {
		if c.hasPrevCLTM && c.prevCLTMLayout == th.cltmLayoutHash && th.cltmThrottledTicks >= c.prevCLTMTicks {
			throttle.HasCLTMInterval = true
			throttle.CLTMIntervalActive = th.cltmThrottledTicks > c.prevCLTMTicks
		}
		c.prevCLTMLayout = th.cltmLayoutHash
		c.prevCLTMTicks = th.cltmThrottledTicks
		c.hasPrevCLTM = true
	} else {
		// Rebaseline across missing CLTM gaps so stale ticks never span an incomplete interval.
		c.hasPrevCLTM = false
		c.prevCLTMLayout = 0
		c.prevCLTMTicks = 0
	}

	type prepared struct {
		idHash        uint64
		nameTruncated bool
		subsystem     string
		normName      string
		unit          string
		joules        float64
	}

	seenHash := make(map[uint64]struct{}, len(samples))
	prep := make([]prepared, 0, len(samples))

	for _, s := range samples {
		if s.joules <= 0 {
			continue
		}
		normName := normalizeChannel(s.channel)
		if normName == "" {
			continue
		}
		idHash := s.idHash
		if idHash == 0 {
			idHash = channelHashGo(s.driverID, s.channelID, s.subgroup, s.channel, s.unit)
		}
		if _, dup := seenHash[idHash]; dup {
			continue
		}
		seenHash[idHash] = struct{}{}

		subsys := inferSubsystem(normName)
		pair := labelPair{subsystem: subsys, normName: normName}
		if owner, exists := c.pairOwners[pair]; exists && owner != idHash {
			// Permanently remember this (subsystem, normName) collides across distinct providers
			// so alternating presence never reassigns a bare label to a different physical source.
			c.collidingPairs[pair] = struct{}{}
		} else if !exists {
			c.pairOwners[pair] = idHash
		}

		prep = append(prep, prepared{
			idHash:        idHash,
			nameTruncated: s.nameTruncated,
			subsystem:     subsys,
			normName:      normName,
			unit:          s.unit,
			joules:        s.joules,
		})
	}

	sort.Slice(prep, func(i, j int) bool {
		return prep[i].idHash < prep[j].idHash
	})

	data := model.IOReportData{
		Available:     len(prep) > 0 || throttle.Available || overflowCount > 0,
		Throttle:      throttle,
		OverflowCount: overflowCount,
	}

	for _, p := range prep {
		pair := labelPair{subsystem: p.subsystem, normName: p.normName}
		chLabel := p.normName
		if _, collides := c.collidingPairs[pair]; collides || p.nameTruncated {
			chLabel = fmt.Sprintf("%s_%08x", p.normName, uint32(p.idHash))
		}

		prev, hasPrev := c.baselines[p.idHash]
		c.baselines[p.idHash] = channelBaseline{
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

func channelHashGo(driverID, channelID uint64, subgroup, channel, unit string) uint64 {
	csg := C.CString(subgroup)
	cch := C.CString(channel)
	cun := C.CString(unit)
	defer C.free(unsafe.Pointer(csg))
	defer C.free(unsafe.Pointer(cch))
	defer C.free(unsafe.Pointer(cun))
	return uint64(C.mse_ioreport_channel_hash(C.uint64_t(driverID), C.uint64_t(channelID), csg, cch, cun))
}

func isCLTMClampState(name string) bool {
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	return C.mse_ioreport_is_cltm_clamp_state(cs) != 0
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
	driverID  uint64
	channelID uint64
	subgroup  string
	channel   string
	unit      string
	raw       int64
}

func replayCBudget(items []rawBudgetItem) (channels []string, resetHashes []uint64, overflow uint64) {
	snap := new(C.mse_ioreport_snapshot_t)
	var nonAgg C.int
	for _, it := range items {
		csg := C.CString(it.subgroup)
		cch := C.CString(it.channel)
		cun := C.CString(it.unit)
		C.mse_ioreport_append_energy_record(
			snap, &nonAgg,
			C.uint64_t(it.driverID), C.uint64_t(it.channelID),
			csg, cch, cun, 0, C.int64_t(it.raw),
		)
		C.free(unsafe.Pointer(csg))
		C.free(unsafe.Pointer(cch))
		C.free(unsafe.Pointer(cun))
	}
	for i := range int(snap.energy_count) {
		channels = append(channels, C.GoString(&snap.energy[i].channel[0]))
	}
	for i := range int(snap.reset_count) {
		resetHashes = append(resetHashes, uint64(snap.reset_hashes[i]))
	}
	return channels, resetHashes, uint64(snap.energy_overflow)
}
