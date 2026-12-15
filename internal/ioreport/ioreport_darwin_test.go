//go:build darwin

package ioreport

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// TestCLTMStateNameClassificationExcludesNoCLTM verifies R01:
// OFF and NO_CLTM must NEVER be counted as GPU thermal clamping; only verified clamp states (P1..P15) count.
func TestCLTMStateNameClassificationExcludesNoCLTM(t *testing.T) {
	for _, excluded := range []string{"", "OFF", "NO_CLTM", "no_cltm", "NONE", "NOMINAL", "IDLE", "UNTHROTTLED", "P0", "UNKNOWN"} {
		if isCLTMClampState(excluded) {
			t.Errorf("isCLTMClampState(%q) = true, want false", excluded)
		}
	}
	for _, clamp := range []string{"P1", "P2", "P15", "p3", "L1", "CLTM1", "CLTM_2"} {
		if !isCLTMClampState(clamp) {
			t.Errorf("isCLTMClampState(%q) = false, want true", clamp)
		}
	}
}

// TestIOReportCBudgetDeduplicatesNearMatchAndPreservesGPU verifies R14:
// 512 duplicate "PCPU Energy" detail records are deduplicated before budgeting and cannot crowd out "GPU Energy".
func TestIOReportCBudgetDeduplicatesNearMatchAndPreservesGPU(t *testing.T) {
	items := make([]rawBudgetItem, 0, 520)
	for range 512 {
		items = append(items, rawBudgetItem{driverID: 1, channelID: 99, subgroup: "CPU", channel: "PCPU Energy", unit: "mJ", raw: 500})
	}
	items = append(items, rawBudgetItem{driverID: 2, channelID: 200, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 987654321})

	channels, _, overflow := replayCBudget(items)
	if overflow != 0 {
		t.Fatalf("expected 0 overflow after deduplicating 512 identical PCPU Energy records, got %d", overflow)
	}
	if len(channels) != 2 {
		t.Fatalf("expected exactly 2 unique channels (PCPU Energy + GPU Energy), got %d: %v", len(channels), channels)
	}
}

// TestIOReportCBudgetPreservesGPUAggregateAfterCPUDetails verifies #8 & R14:
// frozen zero CPU channels emit reset hashes without consuming positive slots, and GPU Energy
// remains reserved even after >448 distinct nonzero non-aggregate detail channels.
func TestIOReportCBudgetPreservesGPUAggregateAfterCPUDetails(t *testing.T) {
	items := make([]rawBudgetItem, 0, 540)
	for i := range 64 {
		items = append(items, rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "CPU", channel: fmt.Sprintf("PCPU%d", i), unit: "mJ", raw: 0})
	}
	for i := range 454 {
		items = append(items, rawBudgetItem{driverID: 1, channelID: uint64(1000 + i), subgroup: "CPU", channel: fmt.Sprintf("ECORE%d", i), unit: "mJ", raw: 100})
	}
	items = append(items, rawBudgetItem{driverID: 2, channelID: 9999, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 987654321})

	channels, resets, overflow := replayCBudget(items)
	if len(resets) != 64 {
		t.Fatalf("expected 64 reset hashes from zero channels, got %d", len(resets))
	}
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

// TestIOReportZeroResetCLTMGapAndAlternatingProviders verifies R01, R12, R13, R15.
func TestIOReportZeroResetCLTMGapAndAlternatingProviders(t *testing.T) {
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	gpuHash := channelHashGo(2, 10, "GPU", "GPU Energy", "nJ")
	railAHash := channelHashGo(3, 1, "SubA", "Rail-1", "mJ")
	railBHash := channelHashGo(4, 2, "SubB", "Rail 1", "mJ")

	// t=0s: GPU Energy = 10 J; Rail-1 (provider A only); CLTM ticks=0 (only NO_CLTM grew natively).
	d0 := col.processSampleLocked(t0, []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 10.0},
		{driverID: 3, channelID: 1, idHash: railAHash, subgroup: "SubA", channel: "Rail-1", unit: "mJ", joules: 5.0},
	}, nil, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc, cltmThrottledTicks: 0,
	}, 0)
	if d0.Throttle.HasCLTMInterval {
		t.Fatalf("first CLTM sample should not claim interval activity")
	}

	// t=1s: GPU Energy resets to 0 (reported via resetHashes); Provider B appears alone with same normalized "rail_1".
	// CLTM clamp ticks still 0 => interval active = false!
	d1 := col.processSampleLocked(t0.Add(1*time.Second), []rawEnergySample{
		{driverID: 4, channelID: 2, idHash: railBHash, subgroup: "SubB", channel: "Rail 1", unit: "mJ", joules: 20.0},
	}, []uint64{gpuHash}, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc, cltmThrottledTicks: 0,
	}, 0)
	if !d1.Throttle.HasCLTMInterval || d1.Throttle.CLTMIntervalActive {
		t.Fatalf("unchanged verified clamp ticks must yield CLTMIntervalActive=false, got %+v", d1.Throttle)
	}
	if len(d1.Energy) != 1 || d1.Energy[0].Channel == "rail_1" {
		t.Fatalf("R15 violation: alternating provider B reused bare label 'rail_1': %+v", d1.Energy)
	}

	// t=2s: GPU Energy returns at 30 J after zero reset at t=1s => MUST NOT emit 10 W across reset (R13)!
	// CLTM missing (gap) => resets baseline!
	d2 := col.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 30.0},
	}, nil, rawThrottleSample{hasCLTM: false}, 0)
	if len(d2.Energy) != 1 || d2.Energy[0].HasPower {
		t.Fatalf("R13 violation: power must NOT be derived across a 0-reset (10J->0->30J), got %+v", d2.Energy)
	}

	// t=12s: GPU Energy at 50 J => valid 10s interval => (50-30)/10 = 2.0 W.
	// CLTM returns after gap => MUST rebaseline (HasCLTMInterval=false), NOT bridge across gap!
	d3 := col.processSampleLocked(t0.Add(12*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 50.0},
	}, nil, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc, cltmThrottledTicks: 500,
	}, 0)
	if !d3.Energy[0].HasPower || math.Abs(d3.Energy[0].PowerWatts-2.0) > 1e-6 {
		t.Fatalf("expected 2.0 W over 10s valid interval, got %+v", d3.Energy[0])
	}
	if d3.Throttle.HasCLTMInterval {
		t.Fatalf("CLTM returning after a missing gap must rebaseline (HasCLTMInterval=false), got %+v", d3.Throttle)
	}

	// t=13s: verified clamp ticks increase (500 -> 650) => CLTMIntervalActive = true!
	d4 := col.processSampleLocked(t0.Add(13*time.Second), nil, nil, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc, cltmThrottledTicks: 650,
	}, 0)
	if !d4.Throttle.HasCLTMInterval || !d4.Throttle.CLTMIntervalActive {
		t.Fatalf("verified clamp increase 500->650 must report CLTMIntervalActive=true, got %+v", d4.Throttle)
	}
}
