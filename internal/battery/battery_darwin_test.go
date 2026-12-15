//go:build darwin

package battery

import (
	"math"
	"testing"
)

func TestBatteryTemperatureDecodeLayouts(t *testing.T) {
	// Apple Silicon pack BatteryData.Temperature: centi-Celsius (3629 => 36.29 C).
	got, ok := decodePackTempC(3629)
	if !ok {
		t.Fatalf("expected pack temp 3629 to decode cleanly")
	}
	if math.Abs(got-36.29) > 1e-4 {
		t.Fatalf("pack temp 3629 = %.4f C, want 36.29 C", got)
	}

	// Out-of-range pack temp must be rejected.
	if _, ok := decodePackTempC(-500); ok {
		t.Fatalf("negative pack temp must be rejected")
	}
	if _, ok := decodePackTempC(12000); ok {
		t.Fatalf("120 C pack temp must be rejected")
	}

	// Legacy parent AppleSmartBattery.Temperature: deci-Kelvin (3051 => 305.1 K => 31.95 C).
	gotParent, ok := decodeParentTempC(3051)
	if !ok {
		t.Fatalf("expected parent temp 3051 dK to decode cleanly")
	}
	if math.Abs(gotParent-31.95) > 1e-4 {
		t.Fatalf("parent temp 3051 = %.4f C, want 31.95 C", gotParent)
	}

	// 0 K or impossible values must be rejected (never emit -242 C).
	for _, bad := range []int64{0, 100, 2700, 5000} {
		if c, ok := decodeParentTempC(bad); ok {
			t.Errorf("parent temp %d should be rejected, got %.2f C", bad, c)
		}
	}
}
