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

func TestDecodeFloat64ShortPayloadsNeverPanic(t *testing.T) {
	badCases := []struct {
		dataType string
		raw      []byte
	}{
		{"flt", nil},
		{"flt", []byte{1, 2, 3}},
		{"ioft", []byte{1, 2, 3, 4, 5, 6, 7}},
		{"sp78", []byte{0x10}},
		{"fpe2", []byte{}},
		{"ui16", []byte{0x01}},
		{"ui32", []byte{0x01, 0x02}},
		{"ch8*", []byte("abcd")},
	}
	for _, tc := range badCases {
		if _, err := DecodeFloat64(tc.dataType, tc.raw); err == nil {
			t.Errorf("DecodeFloat64(%q, len=%d) expected error, got nil", tc.dataType, len(tc.raw))
		}
	}
}

// TestGoldenReplayIntelPreventsCorruptTemp reproduces the real HE-MacPro (Intel Xeon)
// bug where v1.x emitted 59,701 °C under cpu_efficiency_core and raw ui16/ioft keys.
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
	if !ok {
		t.Fatalf("expected Intel Te0T sp78 to classify")
	}
	if spec.Group != "pcie" {
		t.Fatalf("expected Te0T on Intel to map to pcie, got %s", spec.Group)
	}

	// Plausibility guard must reject 59,701 °C, 4 °C, -127 °C, and NaN.
	for _, bad := range []float64{59701.0, 59755.0, 4.0, -127.0, 128.0, math.NaN(), math.Inf(1)} {
		if ok, _ := model.ValidateReading(model.CategoryTemperature, bad); ok {
			t.Errorf("ValidateReading(temperature, %v) should reject corrupt value", bad)
		}
	}
}

// TestGoldenReplayAppleSiliconM4M5 verifies M4/M5 family classification, SoC/Ambient
// separation, and preservation of 0 RPM stopped fans.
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

	// Apple Silicon Te0S is an E-core temp, NEVER PCIe.
	spec, ok := ClassifyKey(KeyMeta{Key: "Te0S", DataType: "flt", DataSize: 4}, platform.FamilyM4, false)
	if !ok || spec.Group != "cpu" {
		t.Fatalf("expected Apple Silicon Te0S to map to cpu, got ok=%v group=%s", ok, spec.Group)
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
