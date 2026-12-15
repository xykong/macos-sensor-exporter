//go:build darwin

package hid

import (
	"context"
	"os"
	"testing"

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
