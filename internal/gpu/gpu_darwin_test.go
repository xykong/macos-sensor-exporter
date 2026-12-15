//go:build darwin

package gpu

import "testing"

// TestBoundedEnumerationZeroLeakAtCapacityPlusOne verifies #1 on the exact production loop:
// N+1 services must release every acquired handle (acquired == released) and report truncation.
func TestBoundedEnumerationZeroLeakAtCapacityPlusOne(t *testing.T) {
	acc, acq, rel, trunc := selftestBoundedEnum(9) // MSE_MAX_GPUS + 1
	if acc != 8 || !trunc {
		t.Fatalf("expected 8 accepted and truncated=true for 9 services, got acc=%d trunc=%v", acc, trunc)
	}
	if acq != rel {
		t.Fatalf("IOKit reference leak at capacity+1: acquired=%d released=%d", acq, rel)
	}

	acc2, acq2, rel2, trunc2 := selftestBoundedEnum(8)
	if acc2 != 8 || trunc2 || acq2 != rel2 {
		t.Fatalf("exact capacity failed: acc=%d trunc=%v acq=%d rel=%d", acc2, trunc2, acq2, rel2)
	}
}
