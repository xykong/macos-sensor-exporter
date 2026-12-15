//go:build darwin

package gpu

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "gpu_darwin.h"
*/
import "C"

import (
	"context"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector reads GPU utilization, unified/allocated memory, and GPU recovery counters
// via public IOKit IOAccelerator PerformanceStatistics without root privileges.
type Collector struct{}

func NewCollector() *Collector { return &Collector{} }

func (c *Collector) Name() string         { return "gpu" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var raw [C.MSE_MAX_GPUS]C.mse_gpu_entry_t
	n := int(C.mse_gpu_collect(&raw[0]))
	for i := range n {
		r := raw[i]
		snap.GPUs = append(snap.GPUs, model.GPUInfo{
			Index:                i,
			Model:                C.GoString(&r.model[0]),
			DeviceUtilization:    float64(r.device_util_pct) / 100.0,
			RendererUtilization:  float64(r.renderer_util_pct) / 100.0,
			TilerUtilization:     float64(r.tiler_util_pct) / 100.0,
			AllocatedMemoryBytes: float64(r.alloc_mem_bytes),
			InUseMemoryBytes:     float64(r.in_use_mem_bytes),
			RecoveryCount:        uint64(r.recovery_count),
			HasDeviceUtilization: r.has_device_util != 0,
			HasRendererUtil:      r.has_renderer_util != 0,
			HasTilerUtil:         r.has_tiler_util != 0,
			HasAllocatedMemory:   r.has_alloc_mem != 0,
			HasInUseMemory:       r.has_in_use_mem != 0,
			HasRecoveryCount:     r.has_recovery_count != 0,
		})
	}
	return 0, nil
}
