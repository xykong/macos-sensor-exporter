//go:build darwin

package thermal

/*
#include <stdint.h>
#include <notify.h>
#include <libkern/OSThermalNotification.h>

static int mse_read_thermal_pressure(uint64_t *state) {
	int token = 0;
	if (notify_register_check(kOSThermalNotificationPressureLevelName, &token) != NOTIFY_STATUS_OK) {
		return -1;
	}
	uint32_t st = notify_get_state(token, state);
	notify_cancel(token);
	return st == NOTIFY_STATUS_OK ? 0 : -1;
}
*/
import "C"

import (
	"context"
	"fmt"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

var levelNames = [...]string{
	"nominal",
	"moderate",
	"heavy",
	"trapping",
	"sleeping",
}

// Collector reads macOS thermal pressure level without root privileges.
type Collector struct{}

func NewCollector() *Collector { return &Collector{} }

func (c *Collector) Name() string         { return "thermal" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var state C.uint64_t
	if C.mse_read_thermal_pressure(&state) != 0 {
		return 0, fmt.Errorf("failed to query %s", "thermalpressurelevel")
	}
	lvl := uint64(state)
	name := fmt.Sprintf("unknown_%d", lvl)
	if lvl < uint64(len(levelNames)) {
		name = levelNames[lvl]
	}
	snap.Thermal = model.ThermalInfo{
		Available: true,
		Level:     lvl,
		LevelName: name,
	}
	return 0, nil
}
