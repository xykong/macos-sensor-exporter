//go:build darwin

package hid

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

func TestProcessHIDRecordsDisambiguatesDuplicatesAndSpecialChars(t *testing.T) {
	col := NewCollector(false)
	records := []rawReading{
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0x1000001a, name: "PMU tdev0", value: 42.5},
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0x1000002b, name: "PMU tdev0", value: 44.0},
		{category: model.CategoryCurrent, unit: model.UnitAmperes, serviceID: 0x20000001, name: "rail-1", value: 1.2},
		{category: model.CategoryCurrent, unit: model.UnitAmperes, serviceID: 0x20000002, name: "rail 1", value: 2.3},
		{category: model.CategoryVoltage, unit: model.UnitVolts, serviceID: 0x30000001, name: "PMU:rail\nA", value: 3.3},
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0x40000001, name: "Broken", value: 999.0},
	}

	out, dropped := col.processHIDRecordsLocked(records)
	if dropped != 1 {
		t.Fatalf("expected 1 corrupt drop, got %d", dropped)
	}
	if len(out) != 5 {
		t.Fatalf("expected all 5 valid distinct HID services preserved, got %d: %+v", len(out), out)
	}

	keys := make(map[string]float64, len(out))
	for _, r := range out {
		keys[r.Key] = r.Value
	}
	if keys["PMU tdev0@1000001a"] != 42.5 || keys["PMU tdev0@1000002b"] != 44.0 {
		t.Fatalf("expected both duplicate PMU services keyed by registry ID, got %+v", keys)
	}
}

// TestHIDAlternatingSiblingsKeepStableRegistryKeys verifies R15:
// when two PMUs with the same Product alternate being nonzero across consecutive scrapes,
// Key always carries the stable registry ID and never collapses both physical PMUs onto one label.
func TestHIDAlternatingSiblingsKeepStableRegistryKeys(t *testing.T) {
	col := NewCollector(false)

	// Scrape 1: only PMU A nonzero (B is 0).
	out1, _ := col.processHIDRecordsLocked([]rawReading{
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0xaaaa, name: "PMU tdev1", value: 41.0},
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0xbbbb, name: "PMU tdev1", value: 0.0},
	})
	// Scrape 2: only PMU B nonzero (A is absent).
	out2, _ := col.processHIDRecordsLocked([]rawReading{
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0xbbbb, name: "PMU tdev1", value: 45.0},
	})
	if len(out1) != 1 || len(out2) != 1 {
		t.Fatalf("expected 1 reading per scrape, got %d and %d", len(out1), len(out2))
	}
	if out1[0].Key != "PMU tdev1@aaaa" || out2[0].Key != "PMU tdev1@bbbb" {
		t.Fatalf("R15 violation: keys must stay bound to registry IDs: scrape1=%q scrape2=%q", out1[0].Key, out2[0].Key)
	}
	if out1[0].Sensor == out2[0].Sensor {
		t.Fatalf("R15 violation: alternating PMUs shared identical sensor label %q", out1[0].Sensor)
	}
}

// TestHIDEnumFailureBackoffAndIntelShortcutRules verifies R17 without requiring hardware faults:
// 1) CopyServices returning NULL across all queries (enumOK=false) fails on scrape 1 AND during backoff;
// 2) enumOK=false on Intel MUST NOT latch intelShortCut;
// 3) enumOK=true with 0 services on Intel succeeds and latches intelShortCut;
// 4) serviceCount>0 with readingCount==0 fails explicitly.
func TestHIDEnumFailureBackoffAndIntelShortcutRules(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// 1. Apple Silicon M5: enumOK=false fails on 1st scrape, stays failing during 30s backoff, recovers after backoff.
	now := t0
	probes := 0
	probeResp := hidProbeResult{clientOK: true, enumOK: false, serviceCount: 0}
	colM5 := NewCollector(false)
	colM5.nowFn = func() time.Time { return now }
	colM5.probeFn = func() hidProbeResult {
		probes++
		return probeResp
	}

	snap1 := model.Snapshot{Hardware: model.HardwareInfo{Family: string(platform.FamilyM5)}}
	if _, err := colM5.Collect(context.Background(), &snap1); err == nil {
		t.Fatalf("R17 violation: enumOK=false on M5 returned nil error")
	}
	if probes != 1 {
		t.Fatalf("expected 1 probe, got %d", probes)
	}
	// Scrape 2 during 30s backoff MUST skip native probe AND still return error!
	now = t0.Add(5 * time.Second)
	snap2 := model.Snapshot{Hardware: model.HardwareInfo{Family: string(platform.FamilyM5)}}
	if _, err := colM5.Collect(context.Background(), &snap2); err == nil {
		t.Fatalf("R17 violation: M5 scrape during enum-failure backoff returned nil error")
	}
	if probes != 1 {
		t.Fatalf("backoff should avoid re-probing before 30s elapsed, got probes=%d", probes)
	}
	// After backoff elapses, healthy probe recovers cleanly.
	now = t0.Add(35 * time.Second)
	probeResp = hidProbeResult{
		clientOK: true, enumOK: true, serviceCount: 1, readingCount: 1,
		records: []rawReading{{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0x1111, name: "PMU tdev0", value: 42.0}},
	}
	snap3 := model.Snapshot{Hardware: model.HardwareInfo{Family: string(platform.FamilyM5)}}
	if _, err := colM5.Collect(context.Background(), &snap3); err != nil || len(snap3.Readings) != 1 {
		t.Fatalf("expected recovery after backoff, got readings=%d err=%v", len(snap3.Readings), err)
	}

	// 2. Intel: enumOK=false MUST return error and MUST NOT latch intelShortCut.
	now = t0
	intelProbes := 0
	colIntel := NewCollector(false)
	colIntel.nowFn = func() time.Time { return now }
	colIntel.probeFn = func() hidProbeResult {
		intelProbes++
		return hidProbeResult{clientOK: true, enumOK: false, serviceCount: 0}
	}
	snapI1 := model.Snapshot{Hardware: model.HardwareInfo{Family: string(platform.FamilyIntel)}}
	if _, err := colIntel.Collect(context.Background(), &snapI1); err == nil {
		t.Fatalf("R17 violation: Intel enumOK=false returned nil")
	}
	if colIntel.intelShortCut {
		t.Fatalf("R17 violation: enumOK=false must NOT latch intelShortCut")
	}

	// 3. Intel: enumOK=true with 0 Apple Silicon services succeeds and latches intelShortCut.
	now = t0.Add(35 * time.Second)
	colIntel.probeFn = func() hidProbeResult {
		intelProbes++
		return hidProbeResult{clientOK: true, enumOK: true, serviceCount: 0}
	}
	snapI2 := model.Snapshot{Hardware: model.HardwareInfo{Family: string(platform.FamilyIntel)}}
	if _, err := colIntel.Collect(context.Background(), &snapI2); err != nil {
		t.Fatalf("Intel confirmed empty enum should succeed, got %v", err)
	}
	if !colIntel.intelShortCut {
		t.Fatalf("Intel confirmed empty enum should latch intelShortCut")
	}
	prevProbes := intelProbes
	if _, err := colIntel.Collect(context.Background(), &snapI2); err != nil || intelProbes != prevProbes {
		t.Fatalf("intelShortCut should skip native probe cleanly: err=%v probes=%d->%d", err, prevProbes, intelProbes)
	}

	// 4. Services found but 0 readable events MUST return error.
	colZeroEvt := NewCollector(false)
	colZeroEvt.probeFn = func() hidProbeResult {
		return hidProbeResult{clientOK: true, enumOK: true, serviceCount: 5, readingCount: 0}
	}
	snapZE := model.Snapshot{Hardware: model.HardwareInfo{Family: string(platform.FamilyM5)}}
	if _, err := colZeroEvt.Collect(context.Background(), &snapZE); err == nil {
		t.Fatalf("R17 violation: serviceCount=5 readingCount=0 must return error")
	}
}

func TestCollectorRepeatedScrapesNoCrash(t *testing.T) {
	if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("skipping live HID hardware test in CI VM")
	}
	hw := platform.Detect()
	col := NewCollector(false)
	var lastCount int
	for i := range 25 {
		snap := model.Snapshot{Hardware: hw}
		if _, err := col.Collect(context.Background(), &snap); err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		lastCount = len(snap.Readings)
	}
	t.Logf("family=%s readings=%d", hw.Family, lastCount)
	if platform.Family(hw.Family).IsAppleSilicon() && lastCount == 0 {
		t.Fatalf("expected nonzero HID readings on Apple Silicon host (%s)", hw.Family)
	}
}
