package smc

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

func TestDecodeFloat64ValidAndSignedTypes(t *testing.T) {
	// flt: 46.5 in IEEE-754 little-endian
	fltBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(fltBuf, math.Float32bits(46.5))

	// ioft: signed 48.16 little-endian (-12.5 => -12.5 * 65536 = -819200)
	ioftNeg := make([]byte, 8)
	vNeg := int64(-12.5 * 65536)
	binary.LittleEndian.PutUint64(ioftNeg, uint64(vNeg))

	// sp78: signed 8.8 big-endian (-5.25 => -1344 => 0xFAC0)
	sp78Neg := make([]byte, 2)
	sNeg := int16(-5.25 * 256)
	binary.BigEndian.PutUint16(sp78Neg, uint16(sNeg))

	// fpe2: unsigned 14.2 big-endian (1200 rpm => 4800 => 0x12C0)
	fpe2Buf := make([]byte, 2)
	binary.BigEndian.PutUint16(fpe2Buf, 1200*4)

	tests := []struct {
		name     string
		dataType string
		raw      []byte
		want     float64
	}{
		{"flt positive", "flt ", fltBuf, 46.5},
		{"ioft signed negative", "ioft", ioftNeg, -12.5},
		{"sp78 signed negative", "sp78", sp78Neg, -5.25},
		{"fpe2 fan rpm", "fpe2", fpe2Buf, 1200.0},
		{"ui8", "ui8 ", []byte{42}, 42.0},
		{"si8 negative", "si8 ", []byte{0xFE}, -2.0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeFloat64(tc.dataType, tc.raw)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if math.Abs(got-tc.want) > 1e-4 {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDecodeFloat64AndUint32RejectShortAndOversizedPayloads(t *testing.T) {
	badFloatCases := []struct {
		dataType string
		raw      []byte
	}{
		{"flt", nil},
		{"flt", []byte{1, 2, 3}},
		{"flt", []byte{1, 2, 3, 4, 5}}, // oversized
		{"ioft", []byte{1, 2, 3, 4, 5, 6, 7}},
		{"ioft", []byte{1, 2, 3, 4, 5, 6, 7, 8, 9}}, // oversized
		{"sp78", []byte{0x10}},
		{"sp78", []byte{0x10, 0x00, 0x00}}, // oversized
		{"fpe2", []byte{}},
		{"ui8", []byte{1, 2}}, // oversized
		{"si8", []byte{1, 2}}, // oversized
		{"ui16", []byte{0x01}},
		{"ui16", []byte{0x01, 0x02, 0x03}}, // oversized
		{"ui32", []byte{0x01, 0x02}},
		{"ui32", []byte{0x01, 0x02, 0x03, 0x04, 0x05}}, // oversized
		{"ch8*", []byte("abcd")},
	}
	for _, tc := range badFloatCases {
		if _, err := DecodeFloat64(tc.dataType, tc.raw); err == nil {
			t.Errorf("DecodeFloat64(%q, len=%d) expected error, got nil", tc.dataType, len(tc.raw))
		}
	}

	badUintCases := []struct {
		dataType string
		raw      []byte
	}{
		{"ui8", []byte{}},
		{"ui8", []byte{1, 2}},
		{"flag", []byte{0, 1}},
		{"ui16", []byte{1}},
		{"ui16", []byte{1, 2, 3}},
		{"ui32", []byte{1, 2, 3}},
		{"ui32", []byte{1, 2, 3, 4, 5}},
	}
	for _, tc := range badUintCases {
		if _, err := DecodeUint32(tc.dataType, tc.raw); err == nil {
			t.Errorf("DecodeUint32(%q, len=%d) expected error, got nil", tc.dataType, len(tc.raw))
		}
	}
}

func TestSafeKeyLabelEncodesNonPrintableReversibly(t *testing.T) {
	if got := SafeKeyLabel("Tp1i"); got != "Tp1i" {
		t.Fatalf("expected printable ASCII preserved, got %q", got)
	}
	raw := string([]byte{0x54, 0xFF, 0x00, 0x41})
	got := SafeKeyLabel(raw)
	if got != "0x54ff0041" {
		t.Fatalf("expected reversible hex encoding 0x54ff0041, got %q", got)
	}
}

// TestGoldenReplayIntelPreventsCorruptTemp reproduces the real HE-MacPro (Intel Xeon)
// bug where v1.x emitted 59,701 °C under cpu_efficiency_core and raw ui16/ioft keys,
// and verifies strict hex-digit third-byte validation for TC?C and Te?T.
func TestGoldenReplayIntelPreventsCorruptTemp(t *testing.T) {
	fam := platform.DetectFamily("Intel(R) Xeon(R) W-3245 CPU @ 3.20GHz", "amd64")
	if fam != platform.FamilyIntel {
		t.Fatalf("expected intel family, got %s", fam)
	}

	// Non-temperature SMC type (ui16/ioft) on a T* key must be rejected for temperature.
	if _, ok := ClassifyKey(KeyMeta{Key: "Te0S", DataType: "ioft", DataSize: 8}, fam, false); ok {
		t.Fatalf("Intel temperature classifier must reject ioft payload")
	}

	// Te0T on Intel with sp78 must map to PCIe, NEVER cpu_efficiency_core.
	spec, ok := ClassifyKey(KeyMeta{Key: "Te0T", DataType: "sp78", DataSize: 2}, fam, false)
	if !ok || spec.Group != "pcie" {
		t.Fatalf("expected Te0T on Intel to map to pcie, got ok=%v group=%s", ok, spec.Group)
	}

	// Arbitrary non-hex third byte must NOT match Intel per-core TC?C or PCIe Te?T.
	if _, ok := ClassifyKey(KeyMeta{Key: "TCzC", DataType: "sp78", DataSize: 2}, fam, false); ok {
		t.Errorf("TCzC must not match Intel per-core rule")
	}
	if _, ok := ClassifyKey(KeyMeta{Key: "TezT", DataType: "sp78", DataSize: 2}, fam, false); ok {
		t.Errorf("TezT must not match Intel PCIe rule")
	}
	if spec, ok := ClassifyKey(KeyMeta{Key: "TCaC", DataType: "sp78", DataSize: 2}, fam, false); !ok || spec.Group != "cpu" {
		t.Errorf("TCaC hex core index should match cpu, got ok=%v group=%s", ok, spec.Group)
	}

	// Plausibility guard must reject 59,701 °C, 4 °C, -127 °C, and NaN.
	for _, bad := range []float64{59701.0, 59755.0, 4.0, -127.0, 128.0, math.NaN(), math.Inf(1)} {
		if ok, _ := model.ValidateReading(model.CategoryTemperature, bad); ok {
			t.Errorf("ValidateReading(temperature, %v) should reject corrupt value", bad)
		}
	}
}

// TestGoldenReplayAppleSiliconM4M5 verifies M4/M5 neutral core classification,
// SoC/Ambient separation, and preservation of 0 RPM stopped fans.
func TestGoldenReplayAppleSiliconM4M5(t *testing.T) {
	for _, tc := range []struct {
		brand string
		want  platform.Family
	}{
		{"Apple M4 Max", platform.FamilyM4},
		{"Apple M5 Max", platform.FamilyM5},
		{"Apple M6 Pro", platform.FamilyM6},
	} {
		if got := platform.DetectFamily(tc.brand, "arm64"); got != tc.want {
			t.Errorf("DetectFamily(%q) = %s, want %s", tc.brand, got, tc.want)
		}
	}

	// Apple Silicon Tp*/Te* use neutral key-preserving identifiers rather than asserting core tier.
	tpSpec, ok := ClassifyKey(KeyMeta{Key: "Tp1i", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	if !ok || tpSpec.Group != "cpu" || tpSpec.Sensor != "cpu_tp_tp1i" {
		t.Fatalf("unexpected M5 Tp1i spec: ok=%v spec=%+v", ok, tpSpec)
	}
	teSpec, ok := ClassifyKey(KeyMeta{Key: "Te0S", DataType: "flt", DataSize: 4}, platform.FamilyM4, false)
	if !ok || teSpec.Group != "cpu" || teSpec.Sensor != "cpu_te_te0s" {
		t.Fatalf("unexpected M4 Te0S spec: ok=%v spec=%+v", ok, teSpec)
	}

	// M5 Max Ta00 is SoC/ANE die; TaLP is ambient/airflow.
	socSpec, ok := ClassifyKey(KeyMeta{Key: "Ta00", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	if !ok || socSpec.Group != "soc" {
		t.Fatalf("expected Ta00 -> soc, got ok=%v group=%s", ok, socSpec.Group)
	}
	ambSpec, ok := ClassifyKey(KeyMeta{Key: "TaLP", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	if !ok || ambSpec.Group != "ambient" {
		t.Fatalf("expected TaLP -> ambient, got ok=%v group=%s", ok, ambSpec.Group)
	}

	// Fan 0 RPM must pass validation (stopped fan is valid).
	if ok, reason := model.ValidateReading(model.CategoryFan, 0.0); !ok {
		t.Fatalf("fan 0 RPM must be accepted, got rejected (%s)", reason)
	}
}

// TestFilterAppleSiliconGatedCPU replays all three edge cases from review #9:
// 1. Hot CPU + exact 40.0 C battery/GPU/ambient + parked CPU core -> non-CPU preserved, parked CPU dropped.
// 2. Genuine cool CPU cores around 40.0 C -> genuine 40.0 C core preserved.
// 3. All CPU cores at 40.0 C -> ambiguous state preserved.
func TestFilterAppleSiliconGatedCPU(t *testing.T) {
	t.Run("preserves_non_cpu_40C_and_drops_parked_cpu", func(t *testing.T) {
		in := []model.Reading{
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp01", Value: 51.0},
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp02", Value: 53.5},
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp05", Value: 40.0}, // parked
			{Category: model.CategoryTemperature, Group: "battery", Key: "TB0T", Value: 40.0},
			{Category: model.CategoryTemperature, Group: "gpu", Key: "Tg0C", Value: 40.0},
			{Category: model.CategoryTemperature, Group: "ambient", Key: "TaLP", Value: 40.0},
		}
		out, dropped := FilterAppleSiliconGatedCPU(in, true)
		if dropped != 1 {
			t.Fatalf("expected exactly 1 parked CPU core dropped, got %d", dropped)
		}
		if len(out) != 5 {
			t.Fatalf("expected 5 readings preserved (including battery/gpu/ambient 40 C), got %d", len(out))
		}
		for _, r := range out {
			if r.Key == "Tp05" {
				t.Errorf("parked CPU core Tp05 should have been filtered")
			}
		}
	})

	t.Run("preserves_genuine_cool_40C_cpu_core", func(t *testing.T) {
		in := []model.Reading{
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp01", Value: 39.5},
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp02", Value: 40.0},
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp03", Value: 41.2},
		}
		out, dropped := FilterAppleSiliconGatedCPU(in, true)
		if dropped != 0 || len(out) != 3 {
			t.Fatalf("genuine cool 40 C core must be preserved, got len=%d dropped=%d", len(out), dropped)
		}
	})

	t.Run("preserves_all_40C_ambiguous_state", func(t *testing.T) {
		in := []model.Reading{
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp01", Value: 40.0},
			{Category: model.CategoryTemperature, Group: "cpu", Key: "Tp02", Value: 40.0},
		}
		out, dropped := FilterAppleSiliconGatedCPU(in, true)
		if dropped != 0 || len(out) != 2 {
			t.Fatalf("ambiguous all-40 C state must be preserved, got len=%d dropped=%d", len(out), dropped)
		}
	})
}

func TestDecodeFanModeDocumentedOnly(t *testing.T) {
	if m, ok := decodeFanMode(0); !ok || m != "auto" {
		t.Fatalf("mode 0 => (%q, %v), want (auto, true)", m, ok)
	}
	if m, ok := decodeFanMode(1); !ok || m != "manual" {
		t.Fatalf("mode 1 => (%q, %v), want (manual, true)", m, ok)
	}
	for _, unknown := range []uint32{2, 3, 255} {
		if m, ok := decodeFanMode(unknown); ok || m != "" {
			t.Errorf("mode %d => (%q, %v), want ('', false)", unknown, m, ok)
		}
	}
}
