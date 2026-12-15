//go:build darwin

package storage

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "storage_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"strings"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector reads I/O statistics from IOBlockStorageDriver and rootless NVMe SMART
// telemetry from IOBlockStorageDevice using stable IORegistry IDs and per-field validity.
type Collector struct{}

func NewCollector() *Collector { return &Collector{} }

func (c *Collector) Name() string         { return "storage" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var raw [C.MSE_MAX_STORAGE_DEVICES]C.mse_storage_device_t
	var truncated C.int
	n := int(C.mse_storage_collect(&raw[0], &truncated))
	if n < 0 {
		return 0, fmt.Errorf("failed to enumerate IOBlockStorageDevice services")
	}
	snap.StorageTrunc = truncated != 0

	for i := range n {
		r := raw[i]
		hasStableID := uint64(r.registry_id) != 0
		id := fmt.Sprintf("0x%x", uint64(r.registry_id))
		if !hasStableID {
			id = fmt.Sprintf("idx_%d", i)
		}
		snap.Storage = append(snap.Storage, model.StorageDeviceInfo{
			ID:                    id,
			HasStableID:           hasStableID,
			Device:                strings.ToValidUTF8(strings.TrimSpace(C.GoString(&r.device[0])), "?"),
			Model:                 strings.ToValidUTF8(strings.TrimSpace(C.GoString(&r.model[0])), "?"),
			HasIOStats:            r.has_io_stats != 0,
			HasBytesRead:          r.has_bytes_read != 0,
			HasBytesWritten:       r.has_bytes_written != 0,
			HasOpsRead:            r.has_ops_read != 0,
			HasOpsWritten:         r.has_ops_written != 0,
			HasErrorsRead:         r.has_errors_read != 0,
			HasErrorsWritten:      r.has_errors_written != 0,
			HasRetriesRead:        r.has_retries_read != 0,
			HasRetriesWritten:     r.has_retries_written != 0,
			BytesReadTotal:        uint64(r.bytes_read),
			BytesWrittenTotal:     uint64(r.bytes_written),
			OpsReadTotal:          uint64(r.ops_read),
			OpsWrittenTotal:       uint64(r.ops_written),
			ErrorsReadTotal:       uint64(r.errors_read),
			ErrorsWrittenTotal:    uint64(r.errors_written),
			RetriesReadTotal:      uint64(r.retries_read),
			RetriesWrittenTotal:   uint64(r.retries_written),
			HasSMART:              r.has_smart != 0,
			HasSMARTTemperature:   r.has_smart_temp != 0,
			TemperatureCelsius:    float64(r.temp_celsius),
			AvailableSpareRatio:   float64(r.avail_spare_ratio),
			SpareThresholdRatio:   float64(r.spare_thresh_ratio),
			PercentageUsedRatio:   float64(r.pct_used_ratio),
			CriticalWarning:       uint8(r.critical_warning),
			MediaErrorsTotal:      float64(r.media_errors),
			DataBytesWrittenTotal: float64(r.smart_bytes_written),
			DataBytesReadTotal:    float64(r.smart_bytes_read),
			PowerOnHoursTotal:     float64(r.power_on_hours),
			UnsafeShutdownsTotal:  float64(r.unsafe_shutdowns),
		})
	}
	return 0, nil
}

func u128ToDouble(lo, hi uint64) float64 {
	return float64(C.mse_storage_u128_to_double(C.uint64_t(lo), C.uint64_t(hi)))
}

func kelvinToCelsius(kelvin uint16) (float64, bool) {
	var out C.double
	if C.mse_storage_kelvin_to_celsius(C.uint16_t(kelvin), &out) == 0 {
		return 0, false
	}
	return float64(out), true
}

func selftestBoundedEnum(total int) (accepted, acquired, released int, truncated bool) {
	var acq, rel, trunc C.int
	acc := int(C.mse_storage_selftest_bounded_enum(C.int(total), &acq, &rel, &trunc))
	return acc, int(acq), int(rel), trunc != 0
}
