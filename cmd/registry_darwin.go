//go:build darwin

package cmd

import (
	"fmt"
	"strings"

	"github.com/xykong/macos-sensor-exporter/internal/battery"
	"github.com/xykong/macos-sensor-exporter/internal/gpu"
	"github.com/xykong/macos-sensor-exporter/internal/gui"
	"github.com/xykong/macos-sensor-exporter/internal/hid"
	"github.com/xykong/macos-sensor-exporter/internal/ioreport"
	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/selfobs"
	"github.com/xykong/macos-sensor-exporter/internal/smc"
	"github.com/xykong/macos-sensor-exporter/internal/storage"
	"github.com/xykong/macos-sensor-exporter/internal/thermal"
)

// CollectorOptions controls which collectors and feature flags are active.
type CollectorOptions struct {
	EnabledList    string // comma-separated explicit collector list; empty = defaults + opt-ins
	EnableIOReport bool
	EnableGUI      bool
	GUIExportUser  bool
	SMCDiscoverAll bool
	HIDForce       bool
}

func buildCollectors(opts CollectorOptions) ([]model.Collector, error) {
	all := []model.Collector{
		smc.NewCollector(opts.SMCDiscoverAll),
		hid.NewCollector(opts.HIDForce),
		thermal.NewCollector(),
		gpu.NewCollector(),
		battery.NewCollector(),
		storage.NewCollector(),
		ioreport.NewCollector(),
		gui.NewCollector(opts.GUIExportUser),
		selfobs.NewCollector(),
	}

	byName := make(map[string]model.Collector, len(all))
	for _, c := range all {
		byName[c.Name()] = c
	}

	if opts.EnabledList != "" {
		var selected []model.Collector
		seen := make(map[string]struct{})
		for _, raw := range strings.Split(opts.EnabledList, ",") {
			name := strings.ToLower(strings.TrimSpace(raw))
			if name == "" {
				continue
			}
			c, ok := byName[name]
			if !ok {
				return nil, fmt.Errorf("unknown collector %q (valid: smc,hid,thermal,gpu,battery,storage,ioreport,gui,self)", name)
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			selected = append(selected, c)
		}
		if len(selected) == 0 {
			return nil, fmt.Errorf("invalid --collectors %q: must specify at least one valid collector name", opts.EnabledList)
		}
		return selected, nil
	}

	var selected []model.Collector
	for _, c := range all {
		if c.DefaultEnabled() {
			selected = append(selected, c)
			continue
		}
		if c.Name() == "ioreport" && opts.EnableIOReport {
			selected = append(selected, c)
		}
		if c.Name() == "gui" && opts.EnableGUI {
			selected = append(selected, c)
		}
	}
	return selected, nil
}
