package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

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
	Use:           "macos-sensor-exporter",
	Short:         "Production-grade Prometheus hardware & platform telemetry exporter for macOS",
	SilenceUsage:  true,
	SilenceErrors: false,
	Long: `macos-sensor-exporter v2 is a rootless, MIT-licensed Prometheus exporter for
macOS and Apple Silicon / Intel hardware telemetry:
  SMC sensors, IOHID sensors, thermal pressure, GPU utilization/memory,
  battery & USB-C PD power, NVMe SMART & storage I/O, optional IOReport
  energy/throttling, and optional GUI session health.`,
	PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
		return initLogger()
	},
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func init() {
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default: $HOME/.macos-sensor-exporter.yaml)")
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "enable debug logging")
	rootCmd.PersistentFlags().StringVar(&logFormat, "log-format", "text", "log format: text or json")
}

func initLogger() error {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	opts := &slog.HandlerOptions{Level: level}
	switch logFormat {
	case "text", "":
		logger = slog.New(slog.NewTextHandler(os.Stderr, opts))
	case "json":
		logger = slog.New(slog.NewJSONHandler(os.Stderr, opts))
	default:
		return fmt.Errorf("invalid --log-format %q (valid: text, json)", logFormat)
	}
	slog.SetDefault(logger)
	return nil
}

// loadCommandConfig constructs an isolated Viper instance bound to cmd's flags with
// precedence: changed CLI flag > MACOS_SENSOR_* env var > config file > flag default.
// Unreadable or malformed explicit --config files fail fast instead of falling back silently.
func loadCommandConfig(cmd *cobra.Command, explicitConfig string) (*viper.Viper, error) {
	v := viper.New()
	v.SetEnvPrefix("MACOS_SENSOR")
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	v.AutomaticEnv()

	if explicitConfig != "" {
		v.SetConfigFile(explicitConfig)
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("failed to read config file %q: %w", explicitConfig, err)
		}
		logger.Info("loaded config file", "path", v.ConfigFileUsed())
	} else {
		if home, err := os.UserHomeDir(); err == nil {
			v.AddConfigPath(home)
		}
		v.AddConfigPath(".")
		v.SetConfigType("yaml")
		v.SetConfigName(".macos-sensor-exporter")
		if err := v.ReadInConfig(); err != nil {
			var notFound viper.ConfigFileNotFoundError
			if !errors.As(err, &notFound) {
				return nil, fmt.Errorf("failed to read config file: %w", err)
			}
		} else {
			logger.Info("loaded config file", "path", v.ConfigFileUsed())
		}
	}

	if cmd != nil {
		if err := v.BindPFlags(cmd.Flags()); err != nil {
			return nil, fmt.Errorf("failed to bind command flags: %w", err)
		}
	}

	return v, nil
}
