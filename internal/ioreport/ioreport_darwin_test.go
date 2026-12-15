//go:build darwin

package ioreport

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// TestCLTMStateClassificationStrict verifies R01:
// known non-clamp states -> 0, verified clamp states (P1..P31, L1..L31, CLTM1..CLTM31) -> 1,
// unknown/unbounded labels (P999, L100, CLTM-100, UNKNOWN) -> -1 (suppresses entire CLTM sample).
func TestCLTMStateClassificationStrict(t *testing.T) {
	for _, nonClamp := range []string{"OFF", "NO_CLTM", "no_cltm", "NONE", "NOMINAL", "IDLE", "UNTHROTTLED"} {
		if got := classifyCLTMState(nonClamp); got != 0 {
			t.Errorf("classifyCLTMState(%q) = %d, want 0 (non-clamp)", nonClamp, got)
		}
	}
	for _, clamp := range []string{"P1", "P2", "P15", "P31", "p3", "L1", "L31", "CLTM1", "CLTM_2", "CLTM31"} {
		if got := classifyCLTMState(clamp); got != 1 {
			t.Errorf("classifyCLTMState(%q) = %d, want 1 (verified clamp)", clamp, got)
		}
	}
	for _, unknown := range []string{"", "P0", "P32", "P999", "L0", "L100", "CLTM-100", "CLTM0", "CLTM32", "UNKNOWN", "FOO"} {
		if got := classifyCLTMState(unknown); got != -1 {
			t.Errorf("classifyCLTMState(%q) = %d, want -1 (unknown layout)", unknown, got)
		}
	}
}

// TestIOReportMissingGroupRetryDoesNotStarve verifies R12:
// frequent 5s scrapes must NOT push nextMissingTryAt forward when no init attempt was made.
func TestIOReportMissingGroupRetryDoesNotStarve(t *testing.T) {
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// Initial open succeeded on GPU only (energy missing, attemptedInit=true) -> due at t0+15s.
	col.updateMissingRetryScheduleLocked(t0, true, true)
	due := col.nextMissingTryAt
	if !due.Equal(t0.Add(15 * time.Second)) {
		t.Fatalf("expected initial retry due at t0+15s, got %v", due.Sub(t0))
	}

	// Simulate 5s scrapes at t0+5s and t0+10s with NO init attempt -> due time MUST NOT slip!
	col.updateMissingRetryScheduleLocked(t0.Add(5*time.Second), true, false)
	col.updateMissingRetryScheduleLocked(t0.Add(10*time.Second), true, false)
	if !col.nextMissingTryAt.Equal(due) {
		t.Fatalf("R12 retry starvation: 5s scrapes pushed nextMissingTryAt from %v to %v", due, col.nextMissingTryAt)
	}

	// At t0+15s retry fires and still fails -> backoff advances to 30s (t0+45s).
	col.updateMissingRetryScheduleLocked(t0.Add(15*time.Second), true, true)
	if !col.nextMissingTryAt.Equal(t0.Add(45 * time.Second)) {
		t.Fatalf("expected second backoff due at t0+45s, got %v", col.nextMissingTryAt.Sub(t0))
	}

	// Once recovered -> backoff resets completely.
	col.updateMissingRetryScheduleLocked(t0.Add(45*time.Second), false, true)
	if !col.nextMissingTryAt.IsZero() || col.missingBackoff != 0 {
		t.Fatalf("expected cleared retry state after recovery")
	}
}

// TestIOReportCBudgetUniqueOverflowAndPerFamilyCap verifies R14:
// duplicate rejected records count once, and 64 distinct CPU Energy IDs cannot displace GPU Energy.
func TestIOReportCBudgetUniqueOverflowAndPerFamilyCap(t *testing.T) {
	items := make([]rawBudgetItem, 0, 600)
	// Fill all 448 non-aggregate detail slots.
	for i := range 448 {
		items = append(items, rawBudgetItem{driverID: 1, channelID: uint64(1000 + i), subgroup: "CPU", channel: fmt.Sprintf("ECORE%d", i), unit: "mJ", raw: 100})
	}
	// Send 10 copies of the same rejected detail channel -> MUST count as 1 unique overflow, not 10!
	for range 10 {
		items = append(items, rawBudgetItem{driverID: 1, channelID: 99999, subgroup: "CPU", channel: "ECORE_EXTRA", unit: "mJ", raw: 100})
	}
	// Send 64 distinct CPU Energy IDs -> capped to MSE_MAX_AGG_PER_FAMILY (4), cannot exhaust GPU Energy slots!
	for i := range 64 {
		items = append(items, rawBudgetItem{driverID: 2, channelID: uint64(5000 + i), subgroup: "CPU", channel: "CPU Energy", unit: "mJ", raw: 500})
	}
	// GPU Energy arrives LAST -> MUST still be retained!
	items = append(items, rawBudgetItem{driverID: 3, channelID: 8888, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 987654321})

	channels, _, _, overflow := replayCBudget(items)
	// Expected unique evictions: 1 (ECORE_EXTRA) + 60 (64 - 4 CPU Energy) = 61!
	if overflow != 61 {
		t.Fatalf("R14 violation: expected 61 unique evictions (1 dup-collapsed detail + 60 excess CPU Energy), got %d", overflow)
	}
	foundGPU := false
	for _, ch := range channels {
		if ch == "GPU Energy" {
			foundGPU = true
			break
		}
	}
	if !foundGPU {
		t.Fatalf("R14 violation: GPU Energy was displaced by 64 distinct CPU Energy IDs")
	}
}

// TestIOReportResetOverflowInvalidatesBaselinesAndDeterministicIDs verifies R13 and R15.
func TestIOReportResetOverflowInvalidatesBaselinesAndDeterministicIDs(t *testing.T) {
	// 1. Trigger reset overflow (>512 unique zero channels) in C helper.
	zeroItems := make([]rawBudgetItem, 0, 520)
	for i := range 520 {
		zeroItems = append(zeroItems, rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "CPU", channel: fmt.Sprintf("Z%d", i), unit: "mJ", raw: 0})
	}
	_, resets, resetOvf, _ := replayCBudget(zeroItems)
	if !resetOvf || len(resets) != 512 {
		t.Fatalf("R13 violation: expected resetOverflow=true and 512 resets, got ovf=%v len=%d", resetOvf, len(resets))
	}

	// 2. When resetOverflow=true at t=1s, GPU Energy (10 J -> resetOverflow -> 30 J) MUST NOT emit 10 W!
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	gpuHash := channelHashGo(2, 10, "GPU", "GPU Energy", "nJ")

	_ = col.processSampleLocked(t0, []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 10.0},
	}, nil, false, rawThrottleSample{}, 0)

	_ = col.processSampleLocked(t0.Add(1*time.Second), nil, resets, true, rawThrottleSample{}, 0)

	d2 := col.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 30.0},
	}, nil, false, rawThrottleSample{}, 0)
	if len(d2.Energy) != 1 || d2.Energy[0].HasPower {
		t.Fatalf("R13 violation: resetOverflow must invalidate uncertain baselines (no 10W across reset), got %+v", d2.Energy)
	}

	// Valid next interval 30 J -> 50 J over 10s => 2.0 W.
	d3 := col.processSampleLocked(t0.Add(12*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 50.0},
	}, nil, false, rawThrottleSample{}, 0)
	if !d3.Energy[0].HasPower || math.Abs(d3.Energy[0].PowerWatts-2.0) > 1e-6 {
		t.Fatalf("expected 2.0 W over valid interval, got %+v", d3.Energy[0])
	}

	// 3. R15: Deterministic restart-safe ChannelID across fresh Collectors (no process-history drift).
	railA := rawEnergySample{driverID: 3, channelID: 1, subgroup: "SubA", channel: "Rail-1", unit: "mJ", joules: 5.0}
	railB := rawEnergySample{driverID: 4, channelID: 2, subgroup: "SubB", channel: "Rail 1", unit: "mJ", joules: 7.0}

	c1 := NewCollector()
	outA1 := c1.processSampleLocked(t0, []rawEnergySample{railA}, nil, false, rawThrottleSample{}, 0)
	c2 := NewCollector() // fresh collector simulating process restart!
	outB2 := c2.processSampleLocked(t0, []rawEnergySample{railB}, nil, false, rawThrottleSample{}, 0)
	outA2 := c2.processSampleLocked(t0.Add(time.Second), []rawEnergySample{railA}, nil, false, rawThrottleSample{}, 0)

	if outA1.Energy[0].ChannelID == "" || outB2.Energy[0].ChannelID == "" {
		t.Fatalf("expected deterministic non-empty ChannelIDs")
	}
	if outA1.Energy[0].ChannelID == outB2.Energy[0].ChannelID {
		t.Fatalf("R15 violation: distinct providers collided on ChannelID %q", outA1.Energy[0].ChannelID)
	}
	if outA1.Energy[0].ChannelID != outA2.Energy[0].ChannelID {
		t.Fatalf("R15 violation: provider A ChannelID drifted across restart: %q vs %q", outA1.Energy[0].ChannelID, outA2.Energy[0].ChannelID)
	}
}
