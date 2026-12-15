package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/xykong/macos-sensor-exporter/internal/exporter"
	"github.com/xykong/macos-sensor-exporter/internal/model"
)

var showCmd = &cobra.Command{
	Use:   "show",
	Short: "Collect and print macOS hardware & platform telemetry once",
	RunE: func(cmd *cobra.Command, _ []string) error {
		v, err := loadCommandConfig(cmd, cfgFile)
		if err != nil {
			return err
		}

		outputFmt, err := getStrictString(v, "output")
		if err != nil {
			return err
		}
		if outputFmt != "table" && outputFmt != "json" {
			return fmt.Errorf("invalid --output %q (valid: table, json)", outputFmt)
		}

		enabledList, err := getStrictString(v, "collectors")
		if err != nil {
			return err
		}
		enIOR, err := getStrictBool(v, "collector-ioreport")
		if err != nil {
			return err
		}
		enGUI, err := getStrictBool(v, "collector-gui")
		if err != nil {
			return err
		}
		guiExportUser, err := getStrictBool(v, "gui-export-user")
		if err != nil {
			return err
		}
		smcAll, err := getStrictBool(v, "smc-discover-all")
		if err != nil {
			return err
		}
		hidForce, err := getStrictBool(v, "hid-force")
		if err != nil {
			return err
		}

		cols, err := buildCollectors(CollectorOptions{
			EnabledList:    enabledList,
			EnableIOReport: enIOR,
			EnableGUI:      enGUI,
			GUIExportUser:  guiExportUser,
			SMCDiscoverAll: smcAll,
			HIDForce:       hidForce,
		})
		if err != nil {
			return err
		}

		engine := exporter.NewEngine(cols, 0, logger)
		defer engine.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		pub, err := engine.CollectSnapshot(ctx)
		if err != nil {
			return fmt.Errorf("collection failed: %w", err)
		}
		snap := pub.Snapshot

		if outputFmt == "json" {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(snap)
		}

		return renderSnapshotTable(os.Stdout, snap)
	},
}

func renderSnapshotTable(out io.Writer, snap *model.Snapshot) error {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	pf := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
	pl := func(s string) { _, _ = fmt.Fprintln(w, s) }

	pf("Host:\t%s (%s, %s, macOS %s %s)\n",
		snap.Hardware.Model, snap.Hardware.Chip, snap.Hardware.Arch, snap.Hardware.OSVersion, snap.Hardware.OSBuild)
	if snap.Thermal.Available {
		pf("Thermal Pressure:\t%s (%d)\n", snap.Thermal.LevelName, snap.Thermal.Level)
	}
	if snap.Self.Available {
		pf("Self:\tmach_ports=%d rss=%.1f MiB\n", snap.Self.MachPortCount, float64(snap.Self.ResidentMemoryBytes)/(1024*1024))
	}
	pl("\nCATEGORY\tSOURCE\tGROUP\tSENSOR\tKEY\tVALUE\tUNIT")
	for _, r := range snap.Readings {
		pf("%s\t%s\t%s\t%s\t%s\t%.3f\t%s\n", r.Category, r.Source, r.Group, r.Sensor, r.Key, r.Value, r.Unit)
	}
	if snap.HasFanCount || len(snap.Fans) > 0 {
		if snap.HasFanCount {
			pf("\nFans Reported (FNum):\t%d\n", snap.FanCount)
		}
		if len(snap.Fans) > 0 {
			pl("FAN\tCURRENT_RPM\tMIN_RPM\tMAX_RPM\tTARGET_RPM\tMODE")
			for _, f := range snap.Fans {
				mode := f.Mode
				if mode == "" {
					mode = "-"
				}
				pf("%d\t%s\t%s\t%s\t%s\t%s\n",
					f.Index,
					fmtOptFloat(f.HasCurrent, "%.0f", f.CurrentRPM),
					fmtOptFloat(f.HasMin, "%.0f", f.MinRPM),
					fmtOptFloat(f.HasMax, "%.0f", f.MaxRPM),
					fmtOptFloat(f.HasTarget, "%.0f", f.TargetRPM),
					mode,
				)
			}
		}
	}
	if len(snap.GPUs) > 0 {
		pl("\nGPU_ID\tMODEL\tDEVICE_UTIL\tALLOC_MIB\tIN_USE_MIB\tRECOVERIES")
		for _, g := range snap.GPUs {
			gid := g.ID
			if gid == "" {
				gid = fmt.Sprintf("%d", g.Index)
			}
			pf("%s\t%s\t%s\t%s\t%s\t%s\n",
				gid, g.Model,
				fmtOptFloat(g.HasDeviceUtilization, "%.0f%%", g.DeviceUtilization*100),
				fmtOptFloat(g.HasAllocatedMemory, "%.1f", g.AllocatedMemoryBytes/(1024*1024)),
				fmtOptFloat(g.HasInUseMemory, "%.1f", g.InUseMemoryBytes/(1024*1024)),
				fmtOptUint64(g.HasRecoveryCount && g.HasStableID, g.RecoveryCount),
			)
		}
	}
	if snap.Battery.Present {
		b := snap.Battery
		pf("\nBattery:\thealth=%s charge=%s cycles=%s/%s temp=%s power=%s adapter=%s\n",
			fmtOptFloat(b.HasHealthRatio, "%.1f%%", b.HealthRatio*100),
			fmtOptFloat(b.HasChargeRatio, "%.1f%%", b.ChargeRatio*100),
			fmtOptUint64(b.HasCycleCount, b.CycleCount),
			fmtOptUint64(b.HasDesignCycleCount, b.DesignCycleCount),
			fmtOptFloat(b.HasTemperature, "%.2f°C", b.TemperatureCelsius),
			fmtOptFloat(b.HasPower, "%.2fW", b.PowerWatts),
			fmtOptFloat(b.HasAdapterWatts, "%.0fW", b.AdapterWatts),
		)
	}
	if len(snap.Storage) > 0 {
		pl("\nSTORAGE_ID\tDEVICE\tMODEL\tTEMP_C\tWEAR_USED\tSPARE\tMEDIA_ERR\tIO_ERR_R/W")
		for _, s := range snap.Storage {
			ioErr := fmt.Sprintf("%s/%s",
				fmtOptUint64(s.HasErrorsRead && s.HasStableID, s.ErrorsReadTotal),
				fmtOptUint64(s.HasErrorsWritten && s.HasStableID, s.ErrorsWrittenTotal),
			)
			if s.HasSMART {
				pf("%s\t%s\t%s\t%s\t%.0f%%\t%.0f%%\t%s\t%s\n",
					s.ID, s.Device, s.Model,
					fmtOptFloat(s.HasSMARTTemperature, "%.1f", s.TemperatureCelsius),
					s.PercentageUsedRatio*100,
					s.AvailableSpareRatio*100,
					fmtOptFloat(s.HasStableID, "%.0f", s.MediaErrorsTotal), ioErr)
			} else {
				pf("%s\t%s\t%s\t-\t-\t-\t-\t%s\n",
					s.ID, s.Device, s.Model, ioErr)
			}
		}
	}
	if snap.IOReport.Available {
		th := snap.IOReport.Throttle
		pf("\nIOReport:\toverflow=%d overflow_saturated=%v reset_overflow=%v uv_warn_total=%s uv_warn_active=%s cltm_ticks=%s cltm_interval_active=%s\n",
			snap.IOReport.OverflowCount,
			snap.IOReport.OverflowSaturated,
			snap.IOReport.ResetOverflow,
			fmtOptUint64(th.HasUVWarnInstances, th.UVWarnInstances),
			fmtOptUint64(th.HasUVWarnActive, th.UVWarnActive),
			fmtOptUint64(th.HasCLTM, th.CLTMThrottledTicks),
			fmtOptBool(th.HasCLTMInterval, th.CLTMIntervalActive),
		)
		if len(snap.IOReport.Energy) > 0 {
			pl("IOREPORT_SUBSYSTEM\tCHANNEL\tCHANNEL_ID\tENERGY_J\tPOWER_W")
			for _, chData := range snap.IOReport.Energy {
				cid := chData.ChannelID
				if cid == "" {
					cid = "-"
				}
				pf("%s\t%s\t%s\t%.6f\t%s\n",
					chData.Subsystem, chData.Channel, cid, chData.EnergyJoules,
					fmtOptFloat(chData.HasPower, "%.3f", chData.PowerWatts),
				)
			}
		}
	}
	if snap.GUISession.Available {
		userStr := "(redacted; pass --gui-export-user)"
		if snap.GUISession.ExportUser {
			if snap.GUISession.HasConsoleUser {
				userStr = fmt.Sprintf("%s (uid=%d)", snap.GUISession.ConsoleUser, snap.GUISession.ConsoleUID)
			} else {
				userStr = "none"
			}
		}
		pf("\nGUI Session:\tactive=%v user=%s on_console=%s login_done=%s\n",
			snap.GUISession.Active, userStr,
			fmtOptBool(snap.GUISession.HasOnConsole, snap.GUISession.OnConsole),
			fmtOptBool(snap.GUISession.HasLoginDone, snap.GUISession.LoginDone),
		)
	}
	pl("\nCOLLECTOR\tOK\tDURATION\tDROPPED\tTRUNCATED\tERROR")
	for _, st := range snap.Collectors {
		pf("%s\t%v\t%s\t%d\t%v\t%s\n", st.Name, st.Success, st.Duration.Round(time.Microsecond), st.DroppedReadings, st.Truncated, st.Error)
	}
	return w.Flush()
}

func fmtOptFloat(ok bool, format string, v float64) string {
	if !ok {
		return "-"
	}
	return fmt.Sprintf(format, v)
}

func fmtOptUint64(ok bool, v uint64) string {
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%d", v)
}

func fmtOptBool(ok bool, v bool) string {
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%v", v)
}

func init() {
	rootCmd.AddCommand(showCmd)
	f := showCmd.Flags()
	f.StringP("output", "o", "table", "output format: table or json")
	f.String("collectors", "", "explicit comma-separated collector list")
	f.Bool("collector-ioreport", false, "include opt-in libIOReport collector")
	f.Bool("collector-gui", false, "include opt-in GUI console session collector")
	f.Bool("gui-export-user", false, "include console username and UID in output (opt-in)")
	f.Bool("smc-discover-all", false, "discover all classified float/fixed-point SMC T/P/V/I keys beyond curated prefixes")
	f.Bool("hid-force", false, "force IOHID queries even if initial probe detected zero HID sensors")
}
