package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/xykong/macos-sensor-exporter/internal/exporter"
)

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the hardened Prometheus exporter HTTP server",
	RunE: func(cmd *cobra.Command, _ []string) error {
		v, err := loadCommandConfig(cmd, cfgFile)
		if err != nil {
			return err
		}

		modeStr := v.GetString("metrics-mode")
		mode := exporter.MetricsMode(modeStr)
		switch mode {
		case exporter.MetricsModeV2, exporter.MetricsModeLegacy, exporter.MetricsModeBoth:
		default:
			return fmt.Errorf("invalid --metrics-mode %q (valid: v2, legacy, both)", modeStr)
		}

		metricsPath := v.GetString("pattern")
		if err := exporter.ValidateMetricsPath(metricsPath); err != nil {
			return fmt.Errorf("invalid --pattern: %w", err)
		}

		cols, err := buildCollectors(CollectorOptions{
			EnabledList:    v.GetString("collectors"),
			EnableIOReport: v.GetBool("collector-ioreport"),
			EnableGUI:      v.GetBool("collector-gui"),
			GUIExportUser:  v.GetBool("gui-export-user"),
			SMCDiscoverAll: v.GetBool("smc-discover-all"),
			HIDForce:       v.GetBool("hid-force"),
		})
		if err != nil {
			return err
		}

		engine := exporter.NewEngine(cols, v.GetDuration("cache-ttl"), logger)

		return exporter.Serve(context.Background(), engine, exporter.ServerConfig{
			ListenAddress:  v.GetString("listen-address"),
			Port:           v.GetInt("port"),
			MetricsPath:    metricsPath,
			MetricsMode:    mode,
			IncludeGoStats: v.GetBool("include-go-metrics"),
			Build:          buildInfo,
			Logger:         logger,
		})
	},
}

func init() {
	rootCmd.AddCommand(startCmd)

	f := startCmd.Flags()
	f.String("listen-address", "", "explicit listen address (e.g. 127.0.0.1:9101); overrides --port when set")
	f.Int("port", 9101, "TCP port to listen on when --listen-address is empty")
	f.String("pattern", "/metrics", "HTTP path for Prometheus metrics")
	f.String("metrics-mode", "v2", "metric schema mode: v2 (recommended), legacy (v1 compatible), or both")
	f.Duration("cache-ttl", 1*time.Second, "snapshot cache TTL to coalesce burst scrapes (0 disables caching)")
	f.String("collectors", "", "explicit comma-separated collector list (default: smc,hid,thermal,gpu,battery,storage,self)")
	f.Bool("collector-ioreport", false, "enable opt-in libIOReport energy & GPU throttling collector")
	f.Bool("collector-gui", false, "enable opt-in macOS GUI console session collector")
	f.Bool("gui-export-user", false, "export console username and UID in macos_gui_session_user_info (opt-in)")
	f.Bool("smc-discover-all", false, "discover all classified float/fixed-point SMC T/P/V/I keys beyond curated prefixes")
	f.Bool("hid-force", false, "force IOHID queries even if initial probe detected zero HID sensors")
	f.Bool("include-go-metrics", false, "include Go runtime and process metrics alongside macOS telemetry")
}
