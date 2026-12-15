//go:build darwin

package battery

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "battery_darwin.h"
*/
import "C"

import (
	"context"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector reads AppleSmartBattery health, cycle count, charge, and USB-C PD adapter
// telemetry. Automatically stays silent on desktop Macs with no battery.
type Collector struct{}

func NewCollector() *Collector { return &Collector{} }

func (c *Collector) Name() string         { return "battery" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var raw C.mse_battery_t
	C.mse_battery_collect(&raw)
	if raw.present == 0 {
		snap.Battery = model.BatteryInfo{Present: false}
		return 0, nil
	}

	b := model.BatteryInfo{
		Present:            true,
		ExternalConnected:  raw.external_connected != 0,
		IsCharging:         raw.is_charging != 0,
		FullyCharged:       raw.fully_charged != 0,
		CycleCount:         uint64(raw.cycle_count),
		DesignCycleCount:   uint64(raw.design_cycle_count),
		RawMaxCapacitymAh:  float64(raw.raw_max_cap_mah),
		DesignCapacitymAh:  float64(raw.design_cap_mah),
		CurrentCapacitymAh: float64(raw.current_cap_mah),
		TemperatureCelsius: float64(raw.temp_celsius),
		PowerWatts:         float64(raw.power_watts),
		AdapterWatts:       float64(raw.adapter_watts),
		AdapterVolts:       float64(raw.adapter_volts),
		AdapterAmperes:     float64(raw.adapter_amps),
		HasTemperature:     raw.has_temp != 0,
		HasAdapter:         raw.has_adapter != 0,
	}
	if b.DesignCapacitymAh > 0 && b.RawMaxCapacitymAh > 0 {
		b.HealthRatio = b.RawMaxCapacitymAh / b.DesignCapacitymAh
	}
	if b.RawMaxCapacitymAh > 0 && b.CurrentCapacitymAh >= 0 {
		b.ChargeRatio = b.CurrentCapacitymAh / b.RawMaxCapacitymAh
		if b.ChargeRatio > 1.0 {
			b.ChargeRatio = 1.0
		}
	}
	snap.Battery = b
	return 0, nil
}
