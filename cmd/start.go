package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/xykong/macos-sensor-exporter/internal/exporter"
)

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the hardened Prometheus exporter HTTP server",
	RunE: func(cmd *cobra.Command, _ []string) error {
		modeStr := viper.GetString("metrics-mode")
		mode := exporter.MetricsMode(modeStr)
		switch mode {
		case exporter.MetricsModeV2, exporter.MetricsModeLegacy, exporter.MetricsModeBoth:
		default:
			return fmt.Errorf("invalid --metrics-mode %q (valid: v2, legacy, both)", modeStr)
		}

		cols, err := buildCollectors(CollectorOptions{
			EnabledList:    viper.GetString("collectors"),
			EnableIOReport: viper.GetBool("collector-ioreport"),
			EnableGUI:      viper.GetBool("collector-gui"),
			SMCDiscoverAll: viper.GetBool("smc-discover-all"),
			HIDForce:       viper.GetBool("hid-force"),
		})
		if err != nil {
			return err
		}

		engine := exporter.NewEngine(cols, viper.GetDuration("cache-ttl"), logger)

		return exporter.Serve(context.Background(), engine, exporter.ServerConfig{
			ListenAddress:  viper.GetString("listen-address"),
			Port:           viper.GetInt("port"),
			MetricsPath:    viper.GetString("pattern"),
			MetricsMode:    mode,
			IncludeGoStats: viper.GetBool("include-go-metrics"),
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
	f.Bool("smc-discover-all", false, "expose all numeric SMC keys discovered on host beyond standard prefixes")
	f.Bool("hid-force", false, "force IOHID queries even if initial probe detected zero HID sensors")
	f.Bool("include-go-metrics", false, "include Go runtime and process metrics alongside macOS telemetry")

	for _, name := range []string{
		"listen-address", "port", "pattern", "metrics-mode", "cache-ttl",
		"collectors", "collector-ioreport", "collector-gui",
		"smc-discover-all", "hid-force", "include-go-metrics",
	} {
		_ = viper.BindPFlag(name, f.Lookup(name))
	}
}
