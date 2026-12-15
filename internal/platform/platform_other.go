//go:build !darwin

package platform

import (
	"runtime"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Detect returns a minimal HardwareInfo stub on non-macOS platforms.
func Detect() model.HardwareInfo {
	return model.HardwareInfo{
		Family: string(FamilyUnknown),
		Arch:   runtime.GOARCH,
	}
}
