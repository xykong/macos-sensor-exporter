package cmd

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/xykong/macos-sensor-exporter/internal/exporter"
)

type resolvedStartOptions struct {
	server     exporter.ServerConfig
	collectors CollectorOptions
	cacheTTL   time.Duration
}

func resolveStartOptions(v *viper.Viper) (resolvedStartOptions, error) {
	modeStr, err := getStrictString(v, "metrics-mode")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	mode := exporter.MetricsMode(modeStr)
	switch mode {
	case exporter.MetricsModeV2, exporter.MetricsModeLegacy, exporter.MetricsModeBoth:
	default:
		return resolvedStartOptions{}, fmt.Errorf("invalid --metrics-mode %q (valid: v2, legacy, both)", modeStr)
	}

	metricsPath, err := getStrictString(v, "pattern")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	if err := exporter.ValidateMetricsPath(metricsPath); err != nil {
		return resolvedStartOptions{}, fmt.Errorf("invalid --pattern: %w", err)
	}

	listenAddr, err := getStrictString(v, "listen-address")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	if listenAddr != "" {
		_, portStr, err := net.SplitHostPort(listenAddr)
		if err != nil {
			return resolvedStartOptions{}, fmt.Errorf("invalid --listen-address %q: %w", listenAddr, err)
		}
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return resolvedStartOptions{}, fmt.Errorf("invalid port %q in --listen-address %q (must be 1..65535)", portStr, listenAddr)
		}
	}

	port, err := getStrictInt(v, "port", 1, 65535)
	if err != nil {
		return resolvedStartOptions{}, err
	}

	cacheTTL, err := getStrictDuration(v, "cache-ttl")
	if err != nil {
		return resolvedStartOptions{}, err
	}

	enabledList, err := getStrictString(v, "collectors")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	enIOR, err := getStrictBool(v, "collector-ioreport")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	enGUI, err := getStrictBool(v, "collector-gui")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	guiExportUser, err := getStrictBool(v, "gui-export-user")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	smcAll, err := getStrictBool(v, "smc-discover-all")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	hidForce, err := getStrictBool(v, "hid-force")
	if err != nil {
		return resolvedStartOptions{}, err
	}
	incGo, err := getStrictBool(v, "include-go-metrics")
	if err != nil {
		return resolvedStartOptions{}, err
	}

	return resolvedStartOptions{
		cacheTTL: cacheTTL,
		collectors: CollectorOptions{
			EnabledList:    enabledList,
			EnableIOReport: enIOR,
			EnableGUI:      enGUI,
			GUIExportUser:  guiExportUser,
			SMCDiscoverAll: smcAll,
			HIDForce:       hidForce,
		},
		server: exporter.ServerConfig{
			ListenAddress:  listenAddr,
			Port:           port,
			MetricsPath:    metricsPath,
			MetricsMode:    mode,
			IncludeGoStats: incGo,
			Build:          buildInfo,
			Logger:         logger,
		},
	}, nil
}

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the hardened Prometheus exporter HTTP server",
	RunE: func(cmd *cobra.Command, _ []string) error {
		v, err := loadCommandConfig(cmd, cfgFile)
		if err != nil {
			return err
		}

		opts, err := resolveStartOptions(v)
		if err != nil {
			return err
		}

		cols, err := buildCollectors(opts.collectors)
		if err != nil {
			return err
		}

		engine := exporter.NewEngine(cols, opts.cacheTTL, logger)
		return exporter.Serve(context.Background(), engine, opts.server)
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
