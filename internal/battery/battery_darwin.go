//go:build darwin

package battery

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "battery_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector reads AppleSmartBattery / AppleSmartBatteryPack health, cycle count,
// temperature, charge, and USB-C PD adapter telemetry with per-field validity.
// Automatically stays silent on desktop Macs with no battery.
type Collector struct{}

func NewCollector() *Collector { return &Collector{} }

func (c *Collector) Name() string         { return "battery" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var raw C.mse_battery_t
	if rc := C.mse_battery_collect(&raw); rc < 0 {
		return 0, fmt.Errorf("failed to inspect AppleSmartBattery properties")
	}
	if raw.present == 0 {
		snap.Battery = model.BatteryInfo{Present: false}
		return 0, nil
	}

	b := model.BatteryInfo{
		Present:              true,
		ExternalConnected:    raw.external_connected != 0,
		IsCharging:           raw.is_charging != 0,
		FullyCharged:         raw.fully_charged != 0,
		CycleCount:           uint64(raw.cycle_count),
		DesignCycleCount:     uint64(raw.design_cycle_count),
		RawMaxCapacitymAh:    float64(raw.raw_max_cap_mah),
		DesignCapacitymAh:    float64(raw.design_cap_mah),
		CurrentCapacitymAh:   float64(raw.current_cap_mah),
		TemperatureCelsius:   float64(raw.temp_celsius),
		PowerWatts:           float64(raw.power_watts),
		AdapterWatts:         float64(raw.adapter_watts),
		AdapterVolts:         float64(raw.adapter_volts),
		AdapterAmperes:       float64(raw.adapter_amps),
		HasExternalConnected: raw.has_external_connected != 0,
		HasIsCharging:        raw.has_is_charging != 0,
		HasFullyCharged:      raw.has_fully_charged != 0,
		HasCycleCount:        raw.has_cycle_count != 0,
		HasDesignCycleCount:  raw.has_design_cycle_count != 0,
		HasRawMaxCapacity:    raw.has_raw_max_cap != 0,
		HasDesignCapacity:    raw.has_design_cap != 0,
		HasCurrentCapacity:   raw.has_current_cap != 0,
		HasTemperature:       raw.has_temp != 0,
		HasPower:             raw.has_power != 0,
		HasAdapter:           raw.has_adapter != 0,
		HasAdapterWatts:      raw.has_adapter_watts != 0,
		HasAdapterVolts:      raw.has_adapter_volts != 0,
		HasAdapterAmperes:    raw.has_adapter_amps != 0,
	}
	if b.HasDesignCapacity && b.HasRawMaxCapacity && b.DesignCapacitymAh > 0 && b.RawMaxCapacitymAh > 0 {
		b.HealthRatio = b.RawMaxCapacitymAh / b.DesignCapacitymAh
		b.HasHealthRatio = true
	}
	if b.HasRawMaxCapacity && b.HasCurrentCapacity && b.RawMaxCapacitymAh > 0 && b.CurrentCapacitymAh >= 0 {
		b.ChargeRatio = b.CurrentCapacitymAh / b.RawMaxCapacitymAh
		if b.ChargeRatio > 1.0 {
			b.ChargeRatio = 1.0
		}
		b.HasChargeRatio = true
	}
	snap.Battery = b
	return 0, nil
}

func decodePackTempC(rawCentiC int64) (float64, bool) {
	var out C.double
	if C.mse_battery_decode_pack_temp_c(C.int64_t(rawCentiC), &out) == 0 {
		return 0, false
	}
	return float64(out), true
}

func decodeParentTempC(rawDeciK int64) (float64, bool) {
	var out C.double
	if C.mse_battery_decode_parent_temp_c(C.int64_t(rawDeciK), &out) == 0 {
		return 0, false
	}
	return float64(out), true
}
