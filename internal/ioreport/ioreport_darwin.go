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
	ioreportInitialBackoff    = 15 * time.Second
	ioreportMaxBackoff        = 5 * time.Minute
	ioreportMinPowerDtSec     = 0.05
	ioreportMaxPowerDtSec     = 300.0
	ioreportStaleExpiry       = 10 * time.Minute
	ioreportMaxKnownAmbiguous = 2048
)

type channelBaseline struct {
	ts     time.Time
	joules float64
	unit   string
}

type rawEnergySample struct {
	driverID  uint64
	channelID uint64
	idHash    uint64
	ambiguous bool
	subgroup  string
	channel   string
	unit      string
	joules    float64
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

// Collector is an opt-in collector backed by dynamically loaded libIOReport.dylib.
// It uses deterministic per-channel source identities from first publication (restart-safe),
// invalidates baselines on zero resets or reset overflow, retries missing groups strictly
// on actual failed attempts (no retry starvation), and verifies GPU_CLTM state names.
type Collector struct {
	mu               sync.Mutex
	closed           bool
	handle           *C.mse_ioreport_handle_t
	nextRetryAt      time.Time
	retryBackoff     time.Duration
	nextMissingTryAt time.Time
	missingBackoff   time.Duration

	energyConsecFails   int
	energyReopenBackoff time.Duration
	nextEnergyReopenAt  time.Time
	gpuConsecFails      int
	gpuReopenBackoff    time.Duration
	nextGPUReopenAt     time.Time

	baselines          map[uint64]channelBaseline
	knownAmbiguous     map[uint64]struct{}
	ambiguousSaturated bool
	hasPrevCLTM        bool
	prevCLTMLayout     uint64
	prevCLTMTicks      uint64
}

func NewCollector() *Collector {
	return &Collector{
		baselines:      make(map[uint64]channelBaseline),
		knownAmbiguous: make(map[uint64]struct{}),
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
	clear(c.knownAmbiguous)
	c.ambiguousSaturated = false
	c.hasPrevCLTM = false
	c.prevCLTMLayout = 0
	c.prevCLTMTicks = 0
	c.energyConsecFails = 0
	c.energyReopenBackoff = 0
	c.nextEnergyReopenAt = time.Time{}
	c.gpuConsecFails = 0
	c.gpuReopenBackoff = 0
	c.nextGPUReopenAt = time.Time{}
}

func advanceBackoff(cur time.Duration) time.Duration {
	if cur == 0 {
		return ioreportInitialBackoff
	}
	next := cur * 2
	if next > ioreportMaxBackoff {
		return ioreportMaxBackoff
	}
	return next
}

// evaluateGroupHealthLocked tracks consecutive unusable observations per group and applies
// bounded reopen backoff on persistent empty subscriptions.
func (c *Collector) evaluateGroupHealthLocked(
	now time.Time,
	energySubscribed, energyUsable bool,
	gpuSubscribed, gpuUsable bool,
	reopenEnergy func(),
	reopenGPU func(),
) {
	if energySubscribed && !energyUsable {
		c.energyConsecFails++
		if c.energyConsecFails >= 2 && (c.nextEnergyReopenAt.IsZero() || !now.Before(c.nextEnergyReopenAt)) {
			if reopenEnergy != nil {
				reopenEnergy()
			}
			clear(c.baselines)
			clear(c.knownAmbiguous)
			c.ambiguousSaturated = false
			c.energyConsecFails = 0
			c.energyReopenBackoff = advanceBackoff(c.energyReopenBackoff)
			c.nextEnergyReopenAt = now.Add(c.energyReopenBackoff)
		}
	} else if energyUsable {
		c.energyConsecFails = 0
		c.energyReopenBackoff = 0
		c.nextEnergyReopenAt = time.Time{}
	}

	if gpuSubscribed && !gpuUsable {
		c.gpuConsecFails++
		c.hasPrevCLTM = false
		if c.gpuConsecFails >= 2 && (c.nextGPUReopenAt.IsZero() || !now.Before(c.nextGPUReopenAt)) {
			if reopenGPU != nil {
				reopenGPU()
			}
			c.gpuConsecFails = 0
			c.gpuReopenBackoff = advanceBackoff(c.gpuReopenBackoff)
			c.nextGPUReopenAt = now.Add(c.gpuReopenBackoff)
		}
	} else if gpuUsable {
		c.gpuConsecFails = 0
		c.gpuReopenBackoff = 0
		c.nextGPUReopenAt = time.Time{}
	}
}

// updateMissingRetryScheduleLocked advances backoff ONLY when an actual initialization
// attempt occurred (preventing frequent scrapes from pushing nextMissingTryAt forward forever).
func (c *Collector) updateMissingRetryScheduleLocked(now time.Time, missingGroup bool, attemptedInit bool) {
	if !missingGroup {
		c.missingBackoff = 0
		c.nextMissingTryAt = time.Time{}
		return
	}
	if !attemptedInit && !c.nextMissingTryAt.IsZero() {
		// No attempt was made on this scrape; keep the existing due deadline intact!
		return
	}
	if c.missingBackoff == 0 {
		c.missingBackoff = ioreportInitialBackoff
	} else {
		c.missingBackoff *= 2
		if c.missingBackoff > ioreportMaxBackoff {
			c.missingBackoff = ioreportMaxBackoff
		}
	}
	c.nextMissingTryAt = now.Add(c.missingBackoff)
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

	attemptedMissingInit := false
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
		attemptedMissingInit = true
		clear(c.baselines)
		c.hasPrevCLTM = false
	} else if !c.nextMissingTryAt.IsZero() && !time.Now().Before(c.nextMissingTryAt) {
		C.mse_ioreport_try_init_missing(c.handle)
		attemptedMissingInit = true
	}

	// Capture sample timestamp AFTER open/subscription setup so dlopen latency
	// never biases the first derived power interval.
	raw := new(C.mse_ioreport_snapshot_t)
	rc := C.mse_ioreport_sample(c.handle, raw)
	sampleTime := time.Now()

	missingGroup := raw.energy_subscribed == 0 || raw.gpu_subscribed == 0
	c.updateMissingRetryScheduleLocked(sampleTime, missingGroup, attemptedMissingInit)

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

	var samples []rawEnergySample
	if raw.energy_sample_ok != 0 {
		n := int(raw.energy_count)
		samples = make([]rawEnergySample, 0, n)
		for i := range n {
			e := raw.energy[i]
			samples = append(samples, rawEnergySample{
				driverID:  uint64(e.driver_id),
				channelID: uint64(e.channel_id),
				idHash:    uint64(e.id_hash),
				ambiguous: e.ambiguous != 0,
				subgroup:  C.GoString(&e.subgroup[0]),
				channel:   C.GoString(&e.channel[0]),
				unit:      C.GoString(&e.unit[0]),
				joules:    float64(e.value_joules),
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

	var anonCollisions []uint64
	if raw.anon_collision_count > 0 {
		an := int(raw.anon_collision_count)
		anonCollisions = make([]uint64, an)
		for i := range an {
			anonCollisions[i] = uint64(raw.anon_collision_hashes[i])
		}
	}
	anonUncertain := raw.anon_uncertain != 0 || raw.anon_collision_overflow != 0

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

	data, err := c.finishSampleLocked(
		sampleTime,
		raw.energy_subscribed != 0, raw.energy_sample_ok != 0,
		raw.gpu_subscribed != 0, raw.gpu_sample_ok != 0,
		samples, resetHashes, raw.reset_overflow != 0,
		anonCollisions, anonUncertain,
		th, uint64(raw.energy_overflow), raw.energy_overflow_saturated != 0,
		func() { C.mse_ioreport_reopen_energy(c.handle) },
		func() { C.mse_ioreport_reopen_gpu(c.handle) },
	)
	snap.IOReport = data
	return 0, err
}

// finishSampleLocked applies resets, ambiguity filtering, and normalization FIRST, then
// evaluates group health and Collect return status strictly from surviving usable observations
// (never treating overflow-only diagnostics as a successful scrape while still preserving
// overflow/truncated diagnostics on snap.IOReport).
func (c *Collector) finishSampleLocked(
	sampleTime time.Time,
	energySubscribed, energySampleOK bool,
	gpuSubscribed, gpuSampleOK bool,
	samples []rawEnergySample,
	resetHashes []uint64,
	resetOverflow bool,
	anonCollisions []uint64,
	anonUncertain bool,
	th rawThrottleSample,
	overflowCount uint64,
	overflowSaturated bool,
	reopenEnergy func(),
	reopenGPU func(),
) (model.IOReportData, error) {
	data := c.processSampleLocked(
		sampleTime, samples, resetHashes,
		resetOverflow, anonCollisions, anonUncertain,
		th, overflowCount, overflowSaturated,
	)

	hasVerifiedResets := energySampleOK && (len(resetHashes) > 0 || resetOverflow)
	// OverflowCount is a pure diagnostic counter, NOT a usable observation (R12).
	energyUsable := energySampleOK && (len(data.Energy) > 0 || hasVerifiedResets)
	gpuUsable := gpuSampleOK && data.Throttle.Available

	c.evaluateGroupHealthLocked(
		sampleTime,
		energySubscribed, energyUsable,
		gpuSubscribed, gpuUsable,
		reopenEnergy, reopenGPU,
	)

	if !energyUsable && !gpuUsable {
		// Preserve OverflowCount/OverflowSaturated/ResetOverflow for collector_truncated &
		// overflow diagnostic metrics while marking Available=false and failing the scrape.
		data.Available = false
		return data, fmt.Errorf("libIOReport returned no usable Energy Model or GPU Stats observations")
	}
	return data, nil
}

// processSampleLocked updates per-channel baselines, invalidates zero-reset or reset-overflow
// baselines, persists proven anonymous collisions and overflow-induced anonymous uncertainty,
// expires stale channels, computes interval power and verified-clamp CLTM activity,
// and emits deterministic 64-bit ChannelIDs from first publication.
func (c *Collector) processSampleLocked(
	now time.Time,
	samples []rawEnergySample,
	resetHashes []uint64,
	resetOverflow bool,
	anonCollisions []uint64,
	anonUncertain bool,
	th rawThrottleSample,
	overflowCount uint64,
	overflowSaturated bool,
) model.IOReportData {
	if resetOverflow {
		// Too many unique zero resets to track individually: invalidate all uncertain baselines.
		clear(c.baselines)
	} else {
		for _, h := range resetHashes {
			delete(c.baselines, h)
		}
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
		c.hasPrevCLTM = false
		c.prevCLTMLayout = 0
		c.prevCLTMTicks = 0
	}

	type prepared struct {
		idHash    uint64
		subsystem string
		normName  string
		unit      string
		joules    float64
	}

	// Persist proven anonymous (0,0) collisions unconditionally (even when resetOverflow is also
	// true in the same frame!) and halt anonymous power derivation conservatively whenever
	// capacity overflow prevents tracking full anonymous collision identity (R15).
	recordKnownAmbiguous := func(idHash uint64) {
		delete(c.baselines, idHash)
		if _, exists := c.knownAmbiguous[idHash]; exists {
			return
		}
		if len(c.knownAmbiguous) < ioreportMaxKnownAmbiguous {
			c.knownAmbiguous[idHash] = struct{}{}
		} else {
			c.ambiguousSaturated = true
		}
	}

	for _, h := range anonCollisions {
		recordKnownAmbiguous(h)
	}
	if anonUncertain {
		c.ambiguousSaturated = true
	}

	scrapeAmbiguous := make(map[uint64]struct{})
	seenAnon := make(map[uint64]struct{})
	for _, s := range samples {
		idHash := s.idHash
		if idHash == 0 {
			idHash = channelHashGo(s.driverID, s.channelID, s.subgroup, s.channel, s.unit)
		}
		if s.ambiguous {
			scrapeAmbiguous[idHash] = struct{}{}
			if s.driverID == 0 && s.channelID == 0 {
				if resetOverflow {
					c.ambiguousSaturated = true
				} else {
					recordKnownAmbiguous(idHash)
				}
			}
			continue
		}
		if s.driverID == 0 && s.channelID == 0 {
			if resetOverflow {
				c.ambiguousSaturated = true
				scrapeAmbiguous[idHash] = struct{}{}
				continue
			}
			if _, dup := seenAnon[idHash]; dup {
				scrapeAmbiguous[idHash] = struct{}{}
				recordKnownAmbiguous(idHash)
			} else {
				seenAnon[idHash] = struct{}{}
			}
		}
	}
	for idHash := range scrapeAmbiguous {
		delete(c.baselines, idHash)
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
		if _, amb := scrapeAmbiguous[idHash]; amb {
			continue
		}
		if s.driverID == 0 && s.channelID == 0 {
			if resetOverflow || c.ambiguousSaturated {
				delete(c.baselines, idHash)
				continue
			}
			if _, known := c.knownAmbiguous[idHash]; known {
				delete(c.baselines, idHash)
				continue
			}
		}
		if _, dup := seenHash[idHash]; dup {
			continue
		}
		seenHash[idHash] = struct{}{}

		prep = append(prep, prepared{
			idHash:    idHash,
			subsystem: inferSubsystem(normName),
			normName:  normName,
			unit:      s.unit,
			joules:    s.joules,
		})
	}

	sort.Slice(prep, func(i, j int) bool {
		return prep[i].idHash < prep[j].idHash
	})

	data := model.IOReportData{
		Available:         len(prep) > 0 || throttle.Available || resetOverflow,
		Throttle:          throttle,
		OverflowCount:     overflowCount,
		OverflowSaturated: overflowSaturated,
		ResetOverflow:     resetOverflow,
	}

	for _, p := range prep {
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
			Channel:      p.normName,
			ChannelID:    fmt.Sprintf("%016x", p.idHash),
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

func classifyCLTMState(name string) int {
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	return int(C.mse_ioreport_classify_cltm_state(cs))
}

func classifyCLTMBytes(raw []byte) int {
	if len(raw) == 0 {
		return -1
	}
	return int(C.mse_ioreport_classify_cltm_bytes((*C.char)(unsafe.Pointer(&raw[0])), C.size_t(len(raw))))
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

type budgetReplayResult struct {
	samples           []rawEnergySample
	channels          []string
	ambiguousFlags    []bool
	resetHashes       []uint64
	resetOverflow     bool
	anonCollisions    []uint64
	anonUncertain     bool
	overflow          uint64
	overflowSaturated bool
}

func replayCBudgetFull(items []rawBudgetItem) budgetReplayResult {
	snap := new(C.mse_ioreport_snapshot_t)
	bstate := new(C.mse_ioreport_budget_state_t)
	for _, it := range items {
		csg := C.CString(it.subgroup)
		cch := C.CString(it.channel)
		cun := C.CString(it.unit)
		C.mse_ioreport_append_energy_record(
			snap, bstate,
			C.uint64_t(it.driverID), C.uint64_t(it.channelID), 0,
			csg, cch, cun, C.int64_t(it.raw),
		)
		C.free(unsafe.Pointer(csg))
		C.free(unsafe.Pointer(cch))
		C.free(unsafe.Pointer(cun))
	}
	C.mse_ioreport_finalize_energy_snapshot(snap)
	res := budgetReplayResult{
		resetOverflow:     snap.reset_overflow != 0,
		anonUncertain:     snap.anon_uncertain != 0 || snap.anon_collision_overflow != 0,
		overflow:          uint64(snap.energy_overflow),
		overflowSaturated: snap.energy_overflow_saturated != 0,
	}
	for i := range int(snap.energy_count) {
		e := snap.energy[i]
		chName := C.GoString(&e.channel[0])
		res.channels = append(res.channels, chName)
		res.ambiguousFlags = append(res.ambiguousFlags, e.ambiguous != 0)
		res.samples = append(res.samples, rawEnergySample{
			driverID:  uint64(e.driver_id),
			channelID: uint64(e.channel_id),
			idHash:    uint64(e.id_hash),
			ambiguous: e.ambiguous != 0,
			subgroup:  C.GoString(&e.subgroup[0]),
			channel:   chName,
			unit:      C.GoString(&e.unit[0]),
			joules:    float64(e.value_joules),
		})
	}
	for i := range int(snap.reset_count) {
		res.resetHashes = append(res.resetHashes, uint64(snap.reset_hashes[i]))
	}
	for i := range int(snap.anon_collision_count) {
		res.anonCollisions = append(res.anonCollisions, uint64(snap.anon_collision_hashes[i]))
	}
	return res
}

func replayCBudget(items []rawBudgetItem) (channels []string, ambiguousFlags []bool, resetHashes []uint64, resetOverflow bool, overflow uint64, overflowSaturated bool) {
	r := replayCBudgetFull(items)
	return r.channels, r.ambiguousFlags, r.resetHashes, r.resetOverflow, r.overflow, r.overflowSaturated
}
