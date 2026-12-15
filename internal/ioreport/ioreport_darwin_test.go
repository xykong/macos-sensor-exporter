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

	d1 := col.processSampleLocked(t0, nil, nil, false, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 100,
	}, 0, false)
	if !d1.Throttle.HasCLTM || d1.Throttle.HasCLTMInterval {
		t.Fatalf("baseline CLTM should not emit interval yet: %+v", d1.Throttle)
	}

	d2 := col.processSampleLocked(t0.Add(5*time.Second), nil, nil, false, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 100,
	}, 0, false)
	if !d2.Throttle.HasCLTMInterval || d2.Throttle.CLTMIntervalActive {
		t.Fatalf("unchanged CLTM ticks should report interval inactive: %+v", d2.Throttle)
	}

	d3 := col.processSampleLocked(t0.Add(10*time.Second), nil, nil, false, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 250,
	}, 0, false)
	if !d3.Throttle.HasCLTMInterval || !d3.Throttle.CLTMIntervalActive {
		t.Fatalf("increased CLTM ticks should report interval active: %+v", d3.Throttle)
	}

	d4 := col.processSampleLocked(t0.Add(15*time.Second), nil, nil, false, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 18, cltmClampStates: 16, cltmLayoutHash: 0xdef2, cltmThrottledTicks: 300,
	}, 0, false)
	if d4.Throttle.HasCLTMInterval {
		t.Fatalf("layout change must suppress interval: %+v", d4.Throttle)
	}

	d5 := col.processSampleLocked(t0.Add(20*time.Second), nil, nil, false, nil, false, rawThrottleSample{hasCLTM: false}, 0, false)
	if d5.Throttle.HasCLTM || d5.Throttle.HasCLTMInterval {
		t.Fatalf("missing CLTM must clear throttle interval: %+v", d5.Throttle)
	}
	d6 := col.processSampleLocked(t0.Add(25*time.Second), nil, nil, false, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 500,
	}, 0, false)
	if d6.Throttle.HasCLTMInterval {
		t.Fatalf("first CLTM sample after gap must re-establish baseline: %+v", d6.Throttle)
	}
	d7 := col.processSampleLocked(t0.Add(30*time.Second), nil, nil, false, nil, false, rawThrottleSample{
		hasCLTM: true, cltmStatesCount: 17, cltmClampStates: 15, cltmLayoutHash: 0xabc1, cltmThrottledTicks: 520,
	}, 0, false)
	if !d7.Throttle.HasCLTMInterval || !d7.Throttle.CLTMIntervalActive {
		t.Fatalf("second CLTM sample after recovery must report active interval: %+v", d7.Throttle)
	}
}

// TestIOReportMissingGroupRetryAndBoundedReopenBackoff verifies R12.
func TestIOReportMissingGroupRetryAndBoundedReopenBackoff(t *testing.T) {
	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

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
	col.evaluateGroupHealthLocked(t0.Add(5*time.Second), true, false, true, false, reopenE, reopenG)
	col.evaluateGroupHealthLocked(t0.Add(10*time.Second), true, false, true, false, reopenE, reopenG)
	if energyReopens != 1 || gpuReopens != 1 {
		t.Fatalf("R12 violation: empty scrapes inside reopen backoff triggered extra reopens e=%d g=%d", energyReopens, gpuReopens)
	}
	col.evaluateGroupHealthLocked(t0.Add(18*time.Second), true, false, true, false, reopenE, reopenG)
	if energyReopens != 2 || gpuReopens != 2 {
		t.Fatalf("expected second reopen after 15s backoff, got e=%d g=%d", energyReopens, gpuReopens)
	}
	col.evaluateGroupHealthLocked(t0.Add(20*time.Second), true, true, true, true, reopenE, reopenG)
	if col.energyReopenBackoff != 0 || col.gpuReopenBackoff != 0 {
		t.Fatalf("expected reopen backoff cleared after usable observations")
	}
}

// TestIOReportCBudgetStrictPerFamilyCapAndOverflowSaturation verifies R14.
func TestIOReportCBudgetStrictPerFamilyCapAndOverflowSaturation(t *testing.T) {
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
	if cpuEnergyCount != 4 || !foundGPU || len(channels) != 4+448+1 || overflow != 60 || sat {
		t.Fatalf("R14 violation: cpu=%d gpu=%v len=%d ovf=%d sat=%v", cpuEnergyCount, foundGPU, len(channels), overflow, sat)
	}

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
		t.Fatalf("R14 saturation violation: want 512 + sat=true, got %d sat=%v", satOvf, isSat)
	}
}

// TestIOReportResetOverflow64BitIDsAndAnonymousAmbiguity verifies R13, R13b, and R15
// including multi-frame persistence across reset_overflow, double-zero anonymous collisions,
// and 512-reset capacity overflow while keeping named channels unaffected.
func TestIOReportResetOverflow64BitIDsAndAnonymousAmbiguity(t *testing.T) {
	zeroItems := make([]rawBudgetItem, 0, 520)
	for i := range 520 {
		zeroItems = append(zeroItems, rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "CPU", channel: fmt.Sprintf("Z%d", i), unit: "mJ", raw: 0})
	}
	_, _, resets, resetOvf, _, _ := replayCBudget(zeroItems)
	if !resetOvf || len(resets) != 512 {
		t.Fatalf("R13 violation: expected resetOverflow=true and 512 resets, got ovf=%v len=%d", resetOvf, len(resets))
	}

	col := NewCollector()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	gpuHash := channelHashGo(2, 10, "GPU", "GPU Energy", "nJ")

	_ = col.processSampleLocked(t0, []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 10.0},
	}, nil, false, nil, false, rawThrottleSample{}, 0, false)

	dReset := col.processSampleLocked(t0.Add(1*time.Second), nil, resets, true, nil, false, rawThrottleSample{}, 0, false)
	if !dReset.ResetOverflow || !dReset.Available {
		t.Fatalf("R13b violation: resetOverflow must surface on IOReportData, got %+v", dReset)
	}

	d2 := col.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 30.0},
	}, nil, false, nil, false, rawThrottleSample{}, 0, false)
	if len(d2.Energy) != 1 || d2.Energy[0].HasPower {
		t.Fatalf("R13 violation: resetOverflow must invalidate uncertain baselines (no 10W across reset), got %+v", d2.Energy)
	}

	d3 := col.processSampleLocked(t0.Add(12*time.Second), []rawEnergySample{
		{driverID: 2, channelID: 10, idHash: gpuHash, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 50.0},
	}, nil, false, nil, false, rawThrottleSample{}, 0, false)
	if !d3.Energy[0].HasPower || math.Abs(d3.Energy[0].PowerWatts-2.0) > 1e-6 {
		t.Fatalf("expected 2.0 W over valid interval, got %+v", d3.Energy[0])
	}

	// Full 64-bit (16-hex) ChannelID separates low-32 colliding pair (90227,90326) vs (154693,154792).
	c64 := NewCollector()
	out64 := c64.processSampleLocked(t0, []rawEnergySample{
		{driverID: 90227, channelID: 90326, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 90227.0},
		{driverID: 154693, channelID: 154792, subgroup: "GPU", channel: "GPU Energy", unit: "nJ", joules: 154693.0},
	}, nil, false, nil, false, rawThrottleSample{}, 0, false)
	if len(out64.Energy) != 2 || len(out64.Energy[0].ChannelID) != 16 || out64.Energy[0].ChannelID == out64.Energy[1].ChannelID {
		t.Fatalf("R15 violation: expected 2 distinct 16-hex ChannelIDs, got %+v", out64.Energy)
	}

	// R15 Case A: Two (0,0) GPU Energy positives + 513 named zeros (reset_overflow=true in SAME frame),
	// followed by A alone (10 J) and B alone (30 J) on scrapes 2 & 3 -> MUST NOT compute 20 W!
	frame1Items := []rawBudgetItem{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: 5},
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: 7},
	}
	for i := range 513 {
		frame1Items = append(frame1Items, rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "CPU", channel: fmt.Sprintf("NZ%d", i), unit: "mJ", raw: 0})
	}
	r1 := replayCBudgetFull(frame1Items)
	if !r1.resetOverflow || len(r1.anonCollisions) != 1 {
		t.Fatalf("R15 Case A C-layer: want resetOverflow=true and 1 proven anonCollision, got ovf=%v cols=%d", r1.resetOverflow, len(r1.anonCollisions))
	}
	cA := NewCollector()
	_ = cA.processSampleLocked(t0, r1.samples, r1.resetHashes, r1.resetOverflow, r1.anonCollisions, r1.anonUncertain, rawThrottleSample{}, r1.overflow, r1.overflowSaturated)
	s2 := cA.processSampleLocked(t0.Add(1*time.Second), []rawEnergySample{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 10},
		{driverID: 7, channelID: 8, subgroup: "CPU", channel: "CPU Energy", unit: "J", joules: 100},
	}, nil, false, nil, false, rawThrottleSample{}, 0, false)
	s3 := cA.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 30},
		{driverID: 7, channelID: 8, subgroup: "CPU", channel: "CPU Energy", unit: "J", joules: 105},
	}, nil, false, nil, false, rawThrottleSample{}, 0, false)
	if len(s2.Energy) != 1 || s2.Energy[0].Channel != "cpu_energy" || len(s3.Energy) != 1 || s3.Energy[0].Channel != "cpu_energy" || !s3.Energy[0].HasPower {
		t.Fatalf("R15 Case A violation: anon collision leaked after reset_overflow or named channel broken: s2=%+v s3=%+v", s2.Energy, s3.Energy)
	}

	// R15 Case B: Two (0,0) GPU Energy ZEROS in frame 1 -> MUST persist collision and suppress frames 2 & 3!
	rZeroDup := replayCBudgetFull([]rawBudgetItem{
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: 0},
		{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: 0},
	})
	if len(rZeroDup.anonCollisions) != 1 {
		t.Fatalf("R15 Case B C-layer: double anonymous zero must record 1 anonCollision, got %d", len(rZeroDup.anonCollisions))
	}
	cB := NewCollector()
	_ = cB.processSampleLocked(t0, rZeroDup.samples, rZeroDup.resetHashes, rZeroDup.resetOverflow, rZeroDup.anonCollisions, rZeroDup.anonUncertain, rawThrottleSample{}, 0, false)
	b2 := cB.processSampleLocked(t0.Add(1*time.Second), []rawEnergySample{{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 10}}, nil, false, nil, false, rawThrottleSample{}, 0, false)
	b3 := cB.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 30}}, nil, false, nil, false, rawThrottleSample{}, 0, false)
	if len(b2.Energy) != 0 || len(b3.Energy) != 0 {
		t.Fatalf("R15 Case B violation: double-zero anonymous collision leaked power across frames: b2=%+v b3=%+v", b2.Energy, b3.Energy)
	}

	// R15 Case C: 512 resets + anon zero + anon pos (BOTH orders) -> sets anonUncertain=true and halts
	// anonymous power derivation on frames 1, 2, AND 3 while keeping named channels intact!
	for _, zeroFirst := range []bool{true, false} {
		items := make([]rawBudgetItem, 0, 520)
		for i := range 512 {
			items = append(items, rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "CPU", channel: fmt.Sprintf("R%d", i), unit: "mJ", raw: 0})
		}
		anonZero := rawBudgetItem{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: 0}
		anonPos := rawBudgetItem{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: 5}
		if zeroFirst {
			items = append(items, anonZero, anonPos)
		} else {
			items = append(items, anonPos, anonZero)
		}
		rc := replayCBudgetFull(items)
		if !rc.resetOverflow || !rc.anonUncertain {
			t.Fatalf("R15 Case C (zeroFirst=%v): want resetOverflow=true & anonUncertain=true, got ovf=%v unc=%v", zeroFirst, rc.resetOverflow, rc.anonUncertain)
		}
		cC := NewCollector()
		_ = cC.processSampleLocked(t0, rc.samples, rc.resetHashes, rc.resetOverflow, rc.anonCollisions, rc.anonUncertain, rawThrottleSample{}, 0, false)
		c2 := cC.processSampleLocked(t0.Add(1*time.Second), []rawEnergySample{{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 10}}, nil, false, nil, false, rawThrottleSample{}, 0, false)
		c3 := cC.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 30}}, nil, false, nil, false, rawThrottleSample{}, 0, false)
		if len(c2.Energy) != 0 || len(c3.Energy) != 0 {
			t.Fatalf("R15 Case C (zeroFirst=%v): anonymous channel resumed power derivation after reset_overflow: c2=%+v c3=%+v", zeroFirst, c2.Energy, c3.Energy)
		}
	}

	// R15a Case D: Negative + positive anonymous (0,0) records in BOTH arrival orders -> MUST
	// record proven collision and suppress cross-source power on scrapes 2 & 3 (while keeping named CPU)!
	for _, negFirst := range []bool{true, false} {
		negRec := rawBudgetItem{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: -1}
		posRec := rawBudgetItem{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", raw: 5}
		items := []rawBudgetItem{posRec, negRec}
		if negFirst {
			items = []rawBudgetItem{negRec, posRec}
		}
		rd := replayCBudgetFull(items)
		if len(rd.anonCollisions) != 1 {
			t.Fatalf("R15a (negFirst=%v): want 1 proven anonCollision, got %d", negFirst, len(rd.anonCollisions))
		}
		cD := NewCollector()
		d1 := cD.processSampleLocked(t0, rd.samples, rd.resetHashes, rd.resetOverflow, rd.anonCollisions, rd.anonUncertain, rawThrottleSample{}, 0, false)
		d2 := cD.processSampleLocked(t0.Add(1*time.Second), []rawEnergySample{
			{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 10},
			{driverID: 7, channelID: 8, subgroup: "CPU", channel: "CPU Energy", unit: "J", joules: 100},
		}, nil, false, nil, false, rawThrottleSample{}, 0, false)
		d3 := cD.processSampleLocked(t0.Add(2*time.Second), []rawEnergySample{
			{driverID: 0, channelID: 0, subgroup: "GPU", channel: "GPU Energy", unit: "J", joules: 30},
			{driverID: 7, channelID: 8, subgroup: "CPU", channel: "CPU Energy", unit: "J", joules: 105},
		}, nil, false, nil, false, rawThrottleSample{}, 0, false)
		if len(d1.Energy) != 0 || len(d2.Energy) != 1 || d2.Energy[0].Channel != "cpu_energy" || len(d3.Energy) != 1 || d3.Energy[0].Channel != "cpu_energy" || !d3.Energy[0].HasPower {
			t.Fatalf("R15a violation (negFirst=%v): negative-positive anon collision leaked power: d1=%+v d2=%+v d3=%+v", negFirst, d1.Energy, d2.Energy, d3.Energy)
		}
	}
}

// TestIOReportPostFilterUnusableReturnsError verifies P2 R12:
// positive records all dropped by ambiguity or normalization ("---") — INCLUDING the 448 vs 449
// overflow boundary where overflowCount==1 — MUST return error, preserve overflow diagnostics,
// and advance reopen backoff.
func TestIOReportPostFilterUnusableReturnsError(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// 1. 448 punctuation-only channels ("---") + empty GPU -> fails, overflow=0.
	items448 := make([]rawBudgetItem, 448)
	for i := range 448 {
		items448[i] = rawBudgetItem{driverID: 1, channelID: uint64(i + 1), subgroup: "Other", channel: "---", unit: "mJ", raw: 10}
	}
	r448 := replayCBudgetFull(items448)
	c448 := NewCollector()
	d448, err448 := c448.finishSampleLocked(t0, true, true, true, true, r448.samples, r448.resetHashes, r448.resetOverflow, r448.anonCollisions, r448.anonUncertain, rawThrottleSample{}, r448.overflow, r448.overflowSaturated, nil, nil)
	if err448 == nil || d448.Available || c448.energyConsecFails != 1 {
		t.Fatalf("R12 (448 filtered): want error + Available=false + fails=1, got err=%v avail=%v fails=%d", err448, d448.Available, c448.energyConsecFails)
	}

	// 2. 449 punctuation-only channels ("---") -> overflowCount=1 MUST STILL FAIL & advance reopen backoff
	// while preserving OverflowCount=1 for diagnostics!
	items449 := append(items448, rawBudgetItem{driverID: 1, channelID: 9999, subgroup: "Other", channel: "---", unit: "mJ", raw: 10})
	r449 := replayCBudgetFull(items449)
	if r449.overflow != 1 {
		t.Fatalf("expected C overflow=1 for 449 detail items, got %d", r449.overflow)
	}
	c449 := NewCollector()
	reopens := 0
	d449a, err449a := c449.finishSampleLocked(t0, true, true, true, true, r449.samples, r449.resetHashes, r449.resetOverflow, r449.anonCollisions, r449.anonUncertain, rawThrottleSample{}, r449.overflow, r449.overflowSaturated, func() { reopens++ }, nil)
	d449b, err449b := c449.finishSampleLocked(t0.Add(2*time.Second), true, true, true, true, r449.samples, r449.resetHashes, r449.resetOverflow, r449.anonCollisions, r449.anonUncertain, rawThrottleSample{}, r449.overflow, r449.overflowSaturated, func() { reopens++ }, nil)
	if err449a == nil || err449b == nil || d449a.Available || d449b.Available {
		t.Fatalf("R12 violation (449 overflow-only): must fail on both scrapes with Available=false: errA=%v errB=%v availA=%v availB=%v", err449a, err449b, d449a.Available, d449b.Available)
	}
	if d449a.OverflowCount != 1 || reopens != 1 || c449.energyReopenBackoff != ioreportInitialBackoff {
		t.Fatalf("R12 violation: expected OverflowCount=1 preserved and reopen backoff engaged, got ovf=%d reopens=%d backoff=%v",
			d449a.OverflowCount, reopens, c449.energyReopenBackoff)
	}

	// 3. Legitimate zero reset + empty GPU -> succeeds!
	c3 := NewCollector()
	if _, err3 := c3.finishSampleLocked(t0, true, true, true, true, nil, []uint64{0xdeadbeef}, false, nil, false, rawThrottleSample{}, 0, false, nil, nil); err3 != nil {
		t.Fatalf("legitimate zero reset should succeed, got %v", err3)
	}

	// 4. Empty energy + valid GPU throttle -> succeeds!
	c4 := NewCollector()
	if _, err4 := c4.finishSampleLocked(t0, true, true, true, true, nil, nil, false, nil, false, rawThrottleSample{hasUVWarnActive: true, uvWarnActive: 0}, 0, false, nil, nil); err4 != nil {
		t.Fatalf("valid single GPU group should succeed, got %v", err4)
	}
}
