//go:build darwin

package ioreport

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// TestIOReportCBudgetPreservesGPUAggregateAfterCPUDetails verifies #8:
// frozen zero CPU channels consume zero budget and aggregate channels (GPU Energy)
// remain reserved even when >448 nonzero per-core CPU detail channels precede them.
func TestIOReportCBudgetPreservesGPUAggregateAfterCPUDetails(t *testing.T) {
	items := make([]rawBudgetItem, 0, 540)
	// 64 frozen zero CPU channels (like rootless macOS 27.2) must NOT consume any slot.
	for i := range 64 {
		items = append(items, rawBudgetItem{subgroup: "CPU", channel: fmt.Sprintf("PCPU%d", i), unit: "mJ", raw: 0})
	}
	// 454 nonzero non-aggregate per-core detail channels (exceeding 448 non-agg budget by 6).
	for i := range 454 {
		items = append(items, rawBudgetItem{subgroup: "CPU", channel: fmt.Sprintf("ECORE%d", i), unit: "mJ", raw: 100})
	}
	// GPU Energy aggregate arrives AFTER all 518 CPU channels — must still be retained!
	items = append(items, rawBudgetItem{subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 987654321})

	channels, overflow := replayCBudget(items)
	if overflow != 6 {
		t.Fatalf("expected overflow=6 (454 - 448), got %d", overflow)
	}
	foundGPU := false
	for _, ch := range channels {
		if ch == "GPU Energy" {
			foundGPU = true
			break
		}
	}
	if !foundGPU {
		t.Fatalf("GPU Energy aggregate was crowded out after 518 CPU channels (retained %d channels)", len(channels))
	}
}

func TestIOReportPerChannelTimingGapResetAndCollision(t *testing.T) {
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// t=0s: GPU Energy = 100 J; two distinct subgroups with colliding normalized names; CLTM ticks = 100.
	d0 := col.processSampleLocked(t0, []rawEnergySample{
		{subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 100.0},
		{subgroup: "SubA", channel: "Rail-1", unit: "mJ", joules: 10.0},
		{subgroup: "SubB", channel: "Rail 1", unit: "mJ", joules: 20.0},
	}, rawThrottleSample{
		hasUVWarnInstances: false, // absent must stay HasUVWarnInstances=false
		hasCLTM:            true,
		cltmStatesCount:    17,
		cltmThrottledTicks: 100,
	}, 0)

	if len(d0.Energy) != 3 {
		t.Fatalf("expected 3 channels (including disambiguated collision), got %d", len(d0.Energy))
	}
	if d0.Throttle.HasUVWarnInstances {
		t.Fatalf("absent UVWarnInstances must not be marked present")
	}
	if d0.Throttle.HasCLTMInterval {
		t.Fatalf("first CLTM sample has no prior interval")
	}

	// t=10s: GPU Energy temporarily missing; CLTM ticks unchanged (100 -> 100 => interval active = false).
	d1 := col.processSampleLocked(t0.Add(10*time.Second), []rawEnergySample{
		{subgroup: "SubA", channel: "Rail-1", unit: "mJ", joules: 15.0},
	}, rawThrottleSample{
		hasCLTM:            true,
		cltmStatesCount:    17,
		cltmThrottledTicks: 100,
	}, 0)
	if !d1.Throttle.HasCLTMInterval || d1.Throttle.CLTMIntervalActive {
		t.Fatalf("unchanged CLTM ticks must report interval active=false, got %+v", d1.Throttle)
	}

	// t=20s: GPU Energy returns at 120 J -> dt must be 20s (1.0 W), NOT 10s (2.0 W)!
	// CLTM ticks increased (100 -> 105) => interval active = true.
	d2 := col.processSampleLocked(t0.Add(20*time.Second), []rawEnergySample{
		{subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 120.0},
	}, rawThrottleSample{
		hasCLTM:            true,
		cltmStatesCount:    17,
		cltmThrottledTicks: 105,
	}, 3)
	if d2.OverflowCount != 3 {
		t.Fatalf("expected overflow count 3, got %d", d2.OverflowCount)
	}
	if !d2.Throttle.HasCLTMInterval || !d2.Throttle.CLTMIntervalActive {
		t.Fatalf("increased CLTM ticks must report interval active=true, got %+v", d2.Throttle)
	}
	if len(d2.Energy) != 1 || !d2.Energy[0].HasPower {
		t.Fatalf("expected GPU Energy with derived power, got %+v", d2.Energy)
	}
	if math.Abs(d2.Energy[0].PowerWatts-1.0) > 1e-6 {
		t.Fatalf("expected 1.0 W across 20s gap (120-100)/20, got %.6f W", d2.Energy[0].PowerWatts)
	}

	// t=30s: counter reset (120 J -> 5 J) must suppress derived power.
	d3 := col.processSampleLocked(t0.Add(30*time.Second), []rawEnergySample{
		{subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 5.0},
	}, rawThrottleSample{}, 0)
	if d3.Energy[0].HasPower {
		t.Fatalf("counter reset must suppress HasPower")
	}

	// t=400s (>300s gap): power must be suppressed across long gap.
	d4 := col.processSampleLocked(t0.Add(400*time.Second), []rawEnergySample{
		{subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 500.0},
	}, rawThrottleSample{}, 0)
	if d4.Energy[0].HasPower {
		t.Fatalf("long >300s gap must suppress HasPower")
	}

	// t=1100s (>10m): stale channel SubA/SubB baselines expired.
	_ = col.processSampleLocked(t0.Add(1100*time.Second), []rawEnergySample{
		{subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 600.0},
	}, rawThrottleSample{}, 0)
	if len(col.baselines) != 1 {
		t.Fatalf("expected stale baselines expired down to 1, got %d", len(col.baselines))
	}
}
