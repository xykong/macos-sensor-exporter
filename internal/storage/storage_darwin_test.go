//go:build darwin

package storage

import (
	"math"
	"testing"
)

func TestNVMe128BitCounterAndTemperatureConversion(t *testing.T) {
	// Fixture [lo=0, hi=1] must decode to 2^64, NEVER 0.
	got := u128ToDouble(0, 1)
	want := math.Ldexp(1, 64)
	if math.Abs(got-want)/want > 1e-12 {
		t.Fatalf("u128(0,1) = %g, want %g", got, want)
	}

	if gotLow := u128ToDouble(12345, 0); gotLow != 12345 {
		t.Fatalf("u128(12345,0) = %g, want 12345", gotLow)
	}

	// 0 K must be rejected (never emit -273.15 C).
	for _, badK := range []uint16{0, 100, 222, 424, 65535} {
		if c, ok := kelvinToCelsius(badK); ok {
			t.Errorf("kelvin %d should be rejected, got %.2f C", badK, c)
		}
	}

	// 314 K => 40.85 C.
	tempC, ok := kelvinToCelsius(314)
	if !ok {
		t.Fatalf("expected 314 K to convert cleanly")
	}
	if math.Abs(tempC-40.85) > 1e-4 {
		t.Fatalf("314 K = %.4f C, want 40.85 C", tempC)
	}
}

// TestBoundedEnumerationZeroLeakAtCapacityPlusOne verifies #1 on the exact production loop:
// 17 disks (MSE_MAX_STORAGE_DEVICES+1) must balance every acquired handle and report truncation.
func TestBoundedEnumerationZeroLeakAtCapacityPlusOne(t *testing.T) {
	acc, acq, rel, trunc := selftestBoundedEnum(17)
	if acc != 16 || !trunc {
		t.Fatalf("expected 16 accepted and truncated=true for 17 disks, got acc=%d trunc=%v", acc, trunc)
	}
	if acq != rel {
		t.Fatalf("IOKit reference leak at capacity+1: acquired=%d released=%d", acq, rel)
	}
}
