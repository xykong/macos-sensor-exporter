//go:build darwin

package hid

import (
	"context"
	"os"
	"testing"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

func TestCollectorRepeatedScrapesNoCrash(t *testing.T) {
	if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("skipping live HID hardware test in CI VM")
	}
	col := NewCollector(false)
	for i := range 25 {
		var snap model.Snapshot
		if _, err := col.Collect(context.Background(), &snap); err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
	}
}
