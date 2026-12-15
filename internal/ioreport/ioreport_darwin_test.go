//go:build darwin

package ioreport

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// TestCLTMStateClassificationStrict verifies R01:
// known non-clamp states -> 0, verified canonical clamp states (P1..P31, L1..L31, CLTM1..CLTM31) -> 1,
// unknown, leading-zero (P01, CLTM_0002), or embedded-NUL labels ("P1\x00x") -> -1.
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
	for _, unknown := range []string{
		"", "P0", "P01", "P001", "P32", "P999",
		"L0", "L01", "L100",
		"CLTM-100", "CLTM0", "CLTM01", "CLTM_0002", "CLTM32",
		"UNKNOWN", "FOO",
	} {
		if got := classifyCLTMState(unknown); got != -1 {
			t.Errorf("classifyCLTMState(%q) = %d, want -1 (unknown/non-canonical layout)", unknown, got)
		}
	}
	if got := classifyCLTMBytes([]byte("P1\x00x")); got != -1 {
		t.Errorf("R01 violation: embedded NUL bytes %q classified as %d, want -1", "P1\\x00x", got)
	}
	if got := classifyCLTMBytes([]byte("P15")); got != 1 {
		t.Errorf("classifyCLTMBytes(\"P15\") = %d, want 1", got)
	}
}

// TestCLTMIntervalStateMachine verifies R01 interval delta transitions, layout resets, missing samples, and recovery.
func TestCLTMIntervalStateMachine(t *testing.T) {
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// 1. Baseline observation: HasCLTM=true, HasCLTMInterval=false (no prior sample).
	d1 := col.processSampleLocked(t0, nil, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 100,
	}, 0, false)
	if !d1.Throttle.HasCLTM || d1.Throttle.HasCLTMInterval {
		t.Fatalf("baseline CLTM should not emit interval yet: %+v", d1.Throttle)
	}

	// 2. Unchanged ticks on same layout -> HasCLTMInterval=true, Active=false.
	d2 := col.processSampleLocked(t0.Add(5*time.Second), nil, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 100,
	}, 0, false)
	if !d2.Throttle.HasCLTMInterval || d2.Throttle.CLTMIntervalActive {
		t.Fatalf("unchanged CLTM ticks should report interval inactive: %+v", d2.Throttle)
	}

	// 3. Increased ticks on same layout -> HasCLTMInterval=true, Active=true.
	d3 := col.processSampleLocked(t0.Add(10*time.Second), nil, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 250,
	}, 0, false)
	if !d3.Throttle.HasCLTMInterval || !d3.Throttle.CLTMIntervalActive {
		t.Fatalf("increased CLTM ticks should report interval active: %+v", d3.Throttle)
	}

	// 4. Layout hash change resets baseline -> HasCLTMInterval=false.
	d4 := col.processSampleLocked(t0.Add(15*time.Second), nil, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 18, cltmClampStates: 16, cltmLayoutHash: 0xdef2, cltmThrottledTicks: 300,
	}, 0, false)
	if d4.Throttle.HasCLTMInterval {
		t.Fatalf("layout change must suppress interval: %+v", d4.Throttle)
	}

	// 5. Missing CLTM clears baseline; next valid sample re-establishes baseline and subsequent sample recovers.
	d5 := col.processSampleLocked(t0.Add(20*time.Second), nil, nil, false, rawThrottleSample{hasCLTM: false}, 0, false)
	if d5.Throttle.HasCLTM || d5.Throttle.HasCLTMInterval {
		t.Fatalf("missing CLTM must clear throttle interval: %+v", d5.Throttle)
	}
	d6 := col.processSampleLocked(t0.Add(25*time.Second), nil, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 500,
	}, 0, false)
	if d6.Throttle.HasCLTMInterval {
		t.Fatalf("first CLTM sample after gap must re-establish baseline: %+v", d6.Throttle)
	}
	d7 := col.processSampleLocked(t0.Add(30*time.Second), nil, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 520,
	}, 0, false)
	if !d7.Throttle.HasCLTMInterval || !d7.Throttle.CLTMIntervalActive {
		t.Fatalf("second CLTM sample after recovery must report active interval: %+v", d7.Throttle)
	}
}

// TestIOReportMissingGroupRetryAndBoundedReopenBackoff verifies R12:
// 1) frequent 5s scrapes never starve missing-group retry;
// 2) persistent empty subscriptions enforce bounded reopen backoff rather than reopening every 2 scrapes.
func TestIOReportMissingGroupRetryAndBoundedReopenBackoff(t *testing.T) {
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// Missing-group non-starvation.
	col.updateMissingRetryScheduleLocked(t0, true, true)
	due := col.nextMissingTryAt
	if !due.Equal(t0.Add(15 * time.Second)) {
		t.Fatalf("expected initial retry due at t0+15s, got %v", due.Sub(t0))
	}
	col.updateMissingRetryScheduleLocked(t0.Add(5*time.Second), true, false)
	col.updateMissingRetryScheduleLocked(t0.Add(10*time.Second), true, false)
	if !col.nextMissingTryAt.Equal(due) {
		t.Fatalf("R12 retry starvation: 5s scrapes pushed nextMissingTryAt from %v to %v", due, col.nextMissingTryAt)
	}
	col.updateMissingRetryScheduleLocked(t0.Add(15*time.Second), true, true)
	if !col.nextMissingTryAt.Equal(t0.Add(45 * time.Second)) {
		t.Fatalf("expected second backoff due at t0+45s, got %v", col.nextMissingTryAt.Sub(t0))
	}
	col.updateMissingRetryScheduleLocked(t0.Add(45*time.Second), false, true)
	if !col.nextMissingTryAt.IsZero() || col.missingBackoff != 0 {
		t.Fatalf("expected cleared retry state after recovery")
	}

	// Persistent empty subscriptions enforce bounded reopen backoff (15s -> 30s).
	energyReopens, gpuReopens := 0, 0
	reopenE := func() { energyReopens++ }
	reopenG := func() { gpuReopens++ }

	col.evaluateGroupHealthLocked(t0, true, false, true, false, reopenE, reopenG)
	if energyReopens != 0 || gpuReopens != 0 {
		t.Fatalf("1st empty sample must not reopen immediately")
	}
	col.evaluateGroupHealthLocked(t0.Add(2*time.Second), true, false, true, false, reopenE, reopenG)
	if energyReopens != 1 || gpuReopens != 1 {
		t.Fatalf("2nd empty sample should trigger first reopen, got e=%d g=%d", energyReopens, gpuReopens)
	}
	// Further empty scrapes within the 15s reopen backoff must NOT reopen again!
	col.evaluateGroupHealthLocked(t0.Add(5*time.Second), true, false, true, false, reopenE, reopenG)
	col.evaluateGroupHealthLocked(t0.Add(10*time.Second), true, false, true, false, reopenE, reopenG)
	if energyReopens != 1 || gpuReopens != 1 {
		t.Fatalf("R12 violation: empty scrapes inside reopen backoff triggered extra reopens e=%d g=%d", energyReopens, gpuReopens)
	}
	// Once 15s backoff elapses (t0+18s), next reopen runs and backoff doubles to 30s.
	col.evaluateGroupHealthLocked(t0.Add(18*time.Second), true, false, true, false, reopenE, reopenG)
	if energyReopens != 2 || gpuReopens != 2 {
		t.Fatalf("expected second reopen after 15s backoff, got e=%d g=%d", energyReopens, gpuReopens)
	}
	// Recovery resets reopen backoff cleanly.
	col.evaluateGroupHealthLocked(t0.Add(20*time.Second), true, true, true, true, reopenE, reopenG)
	if col.energyReopenBackoff != 0 || col.gpuReopenBackoff != 0 {
		t.Fatalf("expected reopen backoff cleared after usable observations")
	}
}

// TestIOReportCBudgetStrictPerFamilyCapAndOverflowSaturation verifies R14:
// 1) 64 distinct CPU Energy IDs arriving FIRST are still capped strictly at 4 (cannot spill into detail slots);
// 2) once the 512-entry rejection dedup table saturates, overflow stops incrementing and sets overflowSaturated=true.
func TestIOReportCBudgetStrictPerFamilyCapAndOverflowSaturation(t *testing.T) {
	// 1. Order-independent strict per-family aggregate cap (aggregates arrive FIRST).
	itemsFirst := make([]rawBudgetItem, 0, 520)
	for i := range 64 {
		itemsFirst = append(itemsFirst, rawBudgetItem{driverID: 2, channelID: uint64(5000 + i), subgroup: "CPU", channel: "CPU Energy", unit: "mJ", raw: 500})
	}
	for i := range 448 {
		itemsFirst = append(itemsFirst, rawBudgetItem{driverID: 1, channelID: uint64(1000 + i), subgroup: "CPU", channel: fmt.Sprintf("ECORE%d", i), unit: "mJ", raw: 100})
	}
	itemsFirst = append(itemsFirst, rawBudgetItem{driverID: 3, channelID: 8888, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 987654321})

	channels, _, _, _, overflow, sat := replayCBudget(itemsFirst)
	cpuEnergyCount, foundGPU := 0, false
	for _, ch := range channels {
		if ch == "CPU Energy" {
			cpuEnergyCount++
		}
		if ch == "GPU Energy" {
			foundGPU = true
		}
	}
	if cpuEnergyCount != 4 {
		t.Fatalf("R14 violation: 64 CPU Energy arriving first retained %d slots, want strictly 4", cpuEnergyCount)
	}
	if !foundGPU || len(channels) != 4+448+1 {
		t.Fatalf("R14 violation: expected 453 retained channels including GPU Energy, got len=%d foundGPU=%v", len(channels), foundGPU)
	}
	if overflow != 60 || sat {
		t.Fatalf("R14 violation: expected 60 unique CPU Energy evictions and saturated=false, got overflow=%d sat=%v", overflow, sat)
	}

	// 2. Overflow dedup saturation: 448 detail + 513 distinct rejected + 9 repeats of the 513th
	// MUST report exact lower bound 512 + overflowSaturated=true (never inflate to 522!).
	satItems := make([]rawBudgetItem, 0, 1000)
	for i := range 448 {
		satItems = append(satItems, rawBudgetItem{driverID: 1, channelID: uint64(1000 + i), subgroup: "CPU", channel: fmt.Sprintf("D%d", i), unit: "mJ", raw: 100})
	}
	for i := range 513 {
		satItems = append(satItems, rawBudgetItem{driverID: 9, channelID: uint64(20000 + i), subgroup: "CPU", channel: fmt.Sprintf("OVF%d", i), unit: "mJ", raw: 100})
	}
	for range 9 {
		satItems = append(satItems, rawBudgetItem{driverID: 9, channelID: 20512, subgroup: "CPU", channel: "OVF512", unit: "mJ", raw: 100})
	}
	_, _, _, _, satOvf, isSat := replayCBudget(satItems)
	if satOvf != 512 || !isSat {
		t.Fatalf("R14 saturation violation: expected exact lower bound 512 and overflowSaturated=true, got overflow=%d sat=%v", satOvf, isSat)
	}
}

// TestIOReportResetOverflow64BitIDsAndAnonymousAmbiguity verifies R13, R13b, and R15.
func TestIOReportResetOverflow64BitIDsAndAnonymousAmbiguity(t *testing.T) {
	// 1. Trigger reset overflow (>512 unique zero channels) in C helper.
	zeroItems := make([]rawBudgetItem, 0, 520)
	for i := range 520 {
		zeroItems = append(zeroItems, rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "CPU", channel: fmt.Sprintf("Z%d", i), unit: "mJ", raw: 0})
	}
	_, _, resets, resetOvf, _, _ := replayCBudget(zeroItems)
	if !resetOvf || len(resets) != 512 {
		t.Fatalf("R13 violation: expected resetOverflow=true and 512 resets, got ovf=%v len=%d", resetOvf, len(resets))
	}

	// 2. When resetOverflow=true at t=1s, ResetOverflow is surfaced in model (R13b) and GPU Energy
	// (10 J -> resetOverflow -> 30 J) MUST NOT emit 10 W (R13).
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	gpuHash := channelHashGo(2, 10, "GPU", "GPU Energy", "nJ")

	_ = col.processSampleLocked(t0, []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 10.0},
	}, nil, false, rawThrottleSample{}, 0, false)

	dReset := col.processSampleLocked(t0.Add(1*time.Second), nil, resets, true, rawThrottleSample{}, 0, false)
	if !dReset.ResetOverflow || !dReset.Available {
		t.Fatalf("R13b violation: resetOverflow must surface on IOReportData, got %+v", dReset)
	}

	d2 := col.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 30.0},
	}, nil, false, rawThrottleSample{}, 0, false)
	if len(d2.Energy) != 1 || d2.Energy[0].HasPower {
		t.Fatalf("R13 violation: resetOverflow must invalidate uncertain baselines (no 10W across reset), got %+v", d2.Energy)
	}

	// Valid next interval 30 J -> 50 J over 10s => 2.0 W.
	d3 := col.processSampleLocked(t0.Add(12*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 50.0},
	}, nil, false, rawThrottleSample{}, 0, false)
	if !d3.Energy[0].HasPower || math.Abs(d3.Energy[0].PowerWatts-2.0) > 1e-6 {
		t.Fatalf("expected 2.0 W over valid interval, got %+v", d3.Energy[0])
	}

	// 3. R15: Full 64-bit (16-hex) ChannelID separates providers whose low 32 bits collide!
	// Proven low-32 collision pair: (90227, 90326) vs (154693, 154792) on ("GPU", "GPU Energy", "nJ").
	c64 := NewCollector()
	out64 := c64.processSampleLocked(t0, []rawEnergySample{
		{driverID: 90227, channelID: 90326, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 90227.0},
		{driverID: 154693, channelID: 154792, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 154693.0},
	}, nil, false, rawThrottleSample{}, 0, false)
	if len(out64.Energy) != 2 {
		t.Fatalf("R15 violation: expected 2 distinct channels, got %d", len(out64.Energy))
	}
	if len(out64.Energy[0].ChannelID) != 16 || len(out64.Energy[1].ChannelID) != 16 {
		t.Fatalf("R15 violation: expected full 16-hex 64-bit ChannelIDs, got %q and %q", out64.Energy[0].ChannelID, out64.Energy[1].ChannelID)
	}
	if out64.Energy[0].ChannelID == out64.Energy[1].ChannelID {
		t.Fatalf("R15 violation: 32-bit colliding pair collapsed to identical ChannelID %q", out64.Energy[0].ChannelID)
	}

	// 4. R15: Anonymous providers lacking valid source IDs (driverID==0 && channelID==0) that
	// collide on metadata MUST be flagged ambiguous in C, suppressed in Go, AND remain suppressed
	// across subsequent alternating-visibility scrapes (never deriving cross-source 20 W!).
	anonItems := []rawBudgetItem{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 1000},
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 2000},
	}
	_, ambFlags, _, _, _, _ := replayCBudget(anonItems)
	if len(ambFlags) != 1 || !ambFlags[0] {
		t.Fatalf("R15 violation: colliding anonymous providers must be flagged ambiguous in C, got %v", ambFlags)
	}
	cAnon := NewCollector()
	outAnon1 := cAnon.processSampleLocked(t0, []rawEnergySample{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 10.0},
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 20.0},
	}, nil, false, rawThrottleSample{}, 0, false)
	if len(outAnon1.Energy) != 0 {
		t.Fatalf("R15 violation: colliding anonymous providers must be suppressed, got %+v", outAnon1.Energy)
	}
	// Scrape 2: provider A alone reports 10 J -> MUST stay suppressed!
	outAnon2 := cAnon.processSampleLocked(t0.Add(1*time.Second), []rawEnergySample{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 10.0},
	}, nil, false, rawThrottleSample{}, 0, false)
	// Scrape 3: provider B alone reports 30 J -> MUST stay suppressed (no 20 W)!
	outAnon3 := cAnon.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 30.0},
	}, nil, false, rawThrottleSample{}, 0, false)
	if len(outAnon2.Energy) != 0 || len(outAnon3.Energy) != 0 {
		t.Fatalf("R15 violation: alternating previously-collided anonymous providers leaked into output/power: s2=%+v s3=%+v", outAnon2.Energy, outAnon3.Energy)
	}

	// 5. R15 reset_overflow arrival-order invariance in C:
	// Fill 512 distinct resets, then feed anonymous zero + positive in BOTH orders -> BOTH ambiguous!
	for _, zeroFirst := range []bool{true, false} {
		items := make([]rawBudgetItem, 0, 520)
		for i := range 512 {
			items = append(items, rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "CPU", channel: fmt.Sprintf("R%d", i), unit: "mJ", raw: 0})
		}
		anonZero := rawBudgetItem{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 0}
		anonPos := rawBudgetItem{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", raw: 5000}
		if zeroFirst {
			items = append(items, anonZero, anonPos)
		} else {
			items = append(items, anonPos, anonZero)
		}
		_, flags, _, rOvf, _, _ := replayCBudget(items)
		if !rOvf || len(flags) != 1 || !flags[0] {
			t.Fatalf("R15 violation (zeroFirst=%v): anonymous positive under reset_overflow must be ambiguous: rOvf=%v flags=%v", zeroFirst, rOvf, flags)
		}
	}
}

// TestIOReportPostFilterUnusableReturnsError verifies P2 R12:
// positive records that are ALL dropped by ambiguity or normalization filtering ("---") with
// empty GPU MUST return an error, set Available=false, and advance energy failure backoff.
func TestIOReportPostFilterUnusableReturnsError(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// 1. Two colliding anonymous positives + empty GPU -> error & energyConsecFails increments.
	c1 := NewCollector()
	d1, err1 := c1.finishSampleLocked(
		t0, true, true, true, true,
		[]rawEnergySample{
			{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 10},
			{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 20},
		},
		nil, false, rawThrottleSample{}, 0, false, nil, nil,
	)
	if err1 == nil || d1.Available || c1.energyConsecFails != 1 {
		t.Fatalf("R12 violation (colliding anon): want error + Available=false + fails=1, got err=%v avail=%v fails=%d",
			err1, d1.Available, c1.energyConsecFails)
	}

	// 2. Single punctuation-only channel "---" + empty GPU -> error & energyConsecFails increments.
	c2 := NewCollector()
	d2, err2 := c2.finishSampleLocked(
		t0, true, true, true, true,
		[]rawEnergySample{
			{driverID: 1, channelID: 1, subgroup: "Other", channel: "---", unit: "mJ", joules: 5},
		},
		nil, false, rawThrottleSample{}, 0, false, nil, nil,
	)
	if err2 == nil || d2.Available || c2.energyConsecFails != 1 {
		t.Fatalf("R12 violation ('---' filtered): want error + Available=false + fails=1, got err=%v avail=%v fails=%d",
			err2, d2.Available, c2.energyConsecFails)
	}

	// 3. Legitimate zero reset + empty GPU -> succeeds!
	c3 := NewCollector()
	if _, err3 := c3.finishSampleLocked(
		t0, true, true, true, true,
		nil, []uint64{0xdeadbeef}, false, rawThrottleSample{}, 0, false, nil, nil,
	); err3 != nil {
		t.Fatalf("legitimate zero reset should succeed, got %v", err3)
	}

	// 4. Empty energy + valid GPU throttle -> succeeds!
	c4 := NewCollector()
	if _, err4 := c4.finishSampleLocked(
		t0, true, true, true, true,
		nil, nil, false, rawThrottleSample{hasUVWarnActive: true, uvWarnActive: 0}, 0, false, nil, nil,
	); err4 != nil {
		t.Fatalf("valid single GPU group should succeed, got %v", err4)
	}
}
