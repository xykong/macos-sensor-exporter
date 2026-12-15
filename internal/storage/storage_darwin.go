//go:build darwin

package storage

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "storage_darwin.h"
*/
import "C"

import (
	"context"
	"strings"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector reads I/O error/byte statistics from IOBlockStorageDriver and
// rootless NVMe SMART health/wear metrics from IOBlockStorageDevice.
type Collector struct{}

func NewCollector() *Collector { return &Collector{} }

func (c *Collector) Name() string         { return "storage" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var raw [C.MSE_MAX_STORAGE_DEVICES]C.mse_storage_device_t
	n := int(C.mse_storage_collect(&raw[0]))
	for i := range n {
		r := raw[i]
		snap.Storage = append(snap.Storage, model.StorageDeviceInfo{
			Device:                strings.TrimSpace(C.GoString(&r.device[0])),
			Model:                 strings.TrimSpace(C.GoString(&r.model[0])),
			HasIOStats:            r.has_io_stats != 0,
			BytesReadTotal:        uint64(r.bytes_read),
			BytesWrittenTotal:     uint64(r.bytes_written),
			OpsReadTotal:          uint64(r.ops_read),
			OpsWrittenTotal:       uint64(r.ops_written),
			ErrorsReadTotal:       uint64(r.errors_read),
			ErrorsWrittenTotal:    uint64(r.errors_written),
			RetriesReadTotal:      uint64(r.retries_read),
			RetriesWrittenTotal:   uint64(r.retries_written),
			HasSMART:              r.has_smart != 0,
			TemperatureCelsius:    float64(r.temp_celsius),
			AvailableSpareRatio:   float64(r.avail_spare_ratio),
			SpareThresholdRatio:   float64(r.spare_thresh_ratio),
			PercentageUsedRatio:   float64(r.pct_used_ratio),
			CriticalWarning:       uint8(r.critical_warning),
			MediaErrorsTotal:      uint64(r.media_errors),
			DataBytesWrittenTotal: float64(r.smart_bytes_written),
			DataBytesReadTotal:    float64(r.smart_bytes_read),
			PowerOnHoursTotal:     uint64(r.power_on_hours),
			UnsafeShutdownsTotal:  uint64(r.unsafe_shutdowns),
		})
	}
	return 0, nil
}
