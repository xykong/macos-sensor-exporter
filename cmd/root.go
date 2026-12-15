package cmd

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/xykong/macos-sensor-exporter/internal/exporter"
)

var (
	cfgFile   string
	verbose   bool
	logFormat string
	buildInfo = exporter.BuildInfo{
		Version: "dev",
		Commit:  "none",
		Date:    "unknown",
	}
	logger = slog.Default()
)

// SetBuildInfo supplies ldflags-injected build metadata to rootCmd and metrics.
func SetBuildInfo(bi exporter.BuildInfo) {
	buildInfo = bi
	rootCmd.Version = fmt.Sprintf("%s (commit %s, built %s, %s)", bi.Version, bi.Commit, bi.Date, bi.GoVersion)
}

var rootCmd = &cobra.Command{
	Use:   "macos-sensor-exporter",
	Short: "Production-grade Prometheus hardware & platform telemetry exporter for macOS",
	Long: `macos-sensor-exporter v2 is a rootless, MIT-licensed Prometheus exporter for
macOS and Apple Silicon / Intel hardware telemetry:
  SMC sensors, IOHID sensors, thermal pressure, GPU utilization/memory,
  battery & USB-C PD power, NVMe SMART & storage I/O, optional IOReport
  energy/throttling, and optional GUI session health.`,
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func init() {
	cobra.OnInitialize(initConfig)

	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default: $HOME/.macos-sensor-exporter.yaml)")
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "enable debug logging")
	rootCmd.PersistentFlags().StringVar(&logFormat, "log-format", "text", "log format: text or json")
}

func initConfig() {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	opts := &slog.HandlerOptions{Level: level}
	if logFormat == "json" {
		logger = slog.New(slog.NewJSONHandler(os.Stderr, opts))
	} else {
		logger = slog.New(slog.NewTextHandler(os.Stderr, opts))
	}
	slog.SetDefault(logger)

	if cfgFile != "" {
		viper.SetConfigFile(cfgFile)
	} else {
		if home, err := os.UserHomeDir(); err == nil {
			viper.AddConfigPath(home)
		}
		viper.AddConfigPath(".")
		viper.SetConfigType("yaml")
		viper.SetConfigName(".macos-sensor-exporter")
	}

	viper.SetEnvPrefix("MACOS_SENSOR")
	viper.AutomaticEnv()

	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			logger.Warn("failed to read config file, using defaults/flags", "error", err)
		}
	} else {
		logger.Info("loaded config file", "path", viper.ConfigFileUsed())
	}
}
