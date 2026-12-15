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
	records := []rawReading{
		// Two distinct PMUs with identical Product string must NOT collapse.
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0x1000001a, name: "PMU tdev0", value: 42.5},
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0x1000002b, name: "PMU tdev0", value: 44.0},
		// Distinct punctuation normalizing to the same token must NOT collapse.
		{category: model.CategoryCurrent, unit: model.UnitAmperes, serviceID: 0x20000001, name: "rail-1", value: 1.2},
		{category: model.CategoryCurrent, unit: model.UnitAmperes, serviceID: 0x20000002, name: "rail 1", value: 2.3},
		// Newline and colon inside Product name survive intact under structured records.
		{category: model.CategoryVoltage, unit: model.UnitVolts, serviceID: 0x30000001, name: "PMU:rail\nA", value: 3.3},
		// Out-of-range temperature dropped.
		{category: model.CategoryTemperature, unit: model.UnitCelsius, serviceID: 0x40000001, name: "Broken", value: 999.0},
	}

	out, dropped := processHIDRecords(records)
	if dropped != 1 {
		t.Fatalf("expected 1 corrupt drop, got %d", dropped)
	}
	if len(out) != 5 {
		t.Fatalf("expected all 5 valid distinct HID services preserved, got %d: %+v", len(out), out)
	}

	sensors := make(map[string]float64, len(out))
	for _, r := range out {
		if _, dup := sensors[r.Sensor]; dup {
			t.Fatalf("duplicate sensor label emitted: %q", r.Sensor)
		}
		sensors[r.Sensor] = r.Value
	}

	if sensors["pmu_tdev0_1000001a"] != 42.5 || sensors["pmu_tdev0_1000002b"] != 44.0 {
		t.Fatalf("expected both duplicate PMU services preserved with registry IDs, got %+v", sensors)
	}
	if sensors["rail_1_20000001"] != 1.2 || sensors["rail_1_20000002"] != 2.3 {
		t.Fatalf("expected rail-1 and rail 1 disambiguated, got %+v", sensors)
	}
	if sensors["pmu_rail_a"] != 3.3 {
		t.Fatalf("expected colon/newline product name parsed cleanly, got %+v", sensors)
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
}
