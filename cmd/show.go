package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/xykong/macos-sensor-exporter/internal/exporter"
)

var (
	showOutput       string
	showCollectors   string
	showIOReport     bool
	showGUI          bool
	showSMCDiscover  bool
)

var showCmd = &cobra.Command{
	Use:   "show",
	Short: "Collect and print macOS hardware & platform telemetry once",
	RunE: func(_ *cobra.Command, _ []string) error {
		cols, err := buildCollectors(CollectorOptions{
			EnabledList:    showCollectors,
			EnableIOReport: showIOReport,
			EnableGUI:      showGUI,
			SMCDiscoverAll: showSMCDiscover,
		})
		if err != nil {
			return err
		}

		engine := exporter.NewEngine(cols, 0, logger)
		defer engine.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		snap, _ := engine.CollectSnapshot(ctx)

		if showOutput == "json" {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(snap)
		}

		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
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
		if len(snap.Fans) > 0 {
			pl("\nFAN\tCURRENT_RPM\tMIN_RPM\tMAX_RPM\tTARGET_RPM\tMODE")
			for _, f := range snap.Fans {
				pf("%d\t%.0f\t%.0f\t%.0f\t%.0f\t%s\n", f.Index, f.CurrentRPM, f.MinRPM, f.MaxRPM, f.TargetRPM, f.Mode)
			}
		}
		if len(snap.GPUs) > 0 {
			pl("\nGPU\tMODEL\tDEVICE_UTIL\tALLOC_MIB\tIN_USE_MIB\tRECOVERIES")
			for _, g := range snap.GPUs {
				pf("%d\t%s\t%.0f%%\t%.1f\t%.1f\t%d\n",
					g.Index, g.Model, g.DeviceUtilization*100,
					g.AllocatedMemoryBytes/(1024*1024), g.InUseMemoryBytes/(1024*1024), g.RecoveryCount)
			}
		}
		if snap.Battery.Present {
			pf("\nBattery:\thealth=%.1f%% charge=%.1f%% cycles=%d/%d adapter=%.0fW\n",
				snap.Battery.HealthRatio*100, snap.Battery.ChargeRatio*100,
				snap.Battery.CycleCount, snap.Battery.DesignCycleCount, snap.Battery.AdapterWatts)
		}
		if len(snap.Storage) > 0 {
			pl("\nSTORAGE\tMODEL\tTEMP_C\tWEAR_USED\tSPARE\tMEDIA_ERR\tIO_ERR_R/W")
			for _, s := range snap.Storage {
				if s.HasSMART {
					pf("%s\t%s\t%.1f\t%.0f%%\t%.0f%%\t%d\t%d/%d\n",
						s.Device, s.Model, s.TemperatureCelsius, s.PercentageUsedRatio*100,
						s.AvailableSpareRatio*100, s.MediaErrorsTotal, s.ErrorsReadTotal, s.ErrorsWrittenTotal)
				} else {
					pf("%s\t%s\t-\t-\t-\t-\t%d/%d\n",
						s.Device, s.Model, s.ErrorsReadTotal, s.ErrorsWrittenTotal)
				}
			}
		}
		if snap.GUISession.Available {
			pf("\nGUI Session:\tactive=%v user=%s uid=%d on_console=%v login_done=%v\n",
				snap.GUISession.Active, snap.GUISession.ConsoleUser, snap.GUISession.ConsoleUID,
				snap.GUISession.OnConsole, snap.GUISession.LoginDone)
		}
		pl("\nCOLLECTOR\tOK\tDURATION\tDROPPED\tERROR")
		for _, st := range snap.Collectors {
			pf("%s\t%v\t%s\t%d\t%s\n", st.Name, st.Success, st.Duration.Round(time.Microsecond), st.DroppedReadings, st.Error)
		}
		return w.Flush()
	},
}

func init() {
	rootCmd.AddCommand(showCmd)
	showCmd.Flags().StringVarP(&showOutput, "output", "o", "table", "output format: table or json")
	showCmd.Flags().StringVar(&showCollectors, "collectors", "", "explicit comma-separated collector list")
	showCmd.Flags().BoolVar(&showIOReport, "collector-ioreport", false, "include opt-in libIOReport collector")
	showCmd.Flags().BoolVar(&showGUI, "collector-gui", false, "include opt-in GUI console session collector")
	showCmd.Flags().BoolVar(&showSMCDiscover, "smc-discover-all", false, "discover all numeric SMC keys")
}
