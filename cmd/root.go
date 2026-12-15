package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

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
		return configureLogger(verbose, logFormat)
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

func configureLogger(isVerbose bool, format string) error {
	level := slog.LevelInfo
	if isVerbose {
		level = slog.LevelDebug
	}
	opts := &slog.HandlerOptions{Level: level}
	switch format {
	case "text", "":
		logger = slog.New(slog.NewTextHandler(os.Stderr, opts))
	case "json":
		logger = slog.New(slog.NewJSONHandler(os.Stderr, opts))
	default:
		return fmt.Errorf("invalid --log-format %q (valid: text, json)", format)
	}
	slog.SetDefault(logger)
	return nil
}

// loadCommandConfig constructs an isolated Viper instance bound to cmd's local and
// inherited flags with precedence: changed CLI flag > MACOS_SENSOR_* env var > config file > default.
// Unreadable explicit --config files and explicit YAML null values fail fast instead of
// silently falling back to wildcard listeners or zero defaults.
func loadCommandConfig(cmd *cobra.Command, explicitConfig string) (*viper.Viper, error) {
	v := viper.New()
	v.SetEnvPrefix("MACOS_SENSOR")
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	v.AutomaticEnv()

	configLoaded := false
	if explicitConfig != "" {
		v.SetConfigFile(explicitConfig)
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("failed to read config file %q: %w", explicitConfig, err)
		}
		configLoaded = true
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
			configLoaded = true
		}
	}

	// Detect explicit YAML `key: null` entries BEFORE binding flag defaults so an explicit
	// null (e.g. `listen-address: null` or `port:`) never silently falls back to a wildcard
	// listener or zero default. Note: Viper's InConfig(k) returns false when the value is
	// nil, whereas AllKeys() on a fresh Viper instance contains only keys loaded from the
	// config file.
	if configLoaded {
		for _, k := range v.AllKeys() {
			if v.Get(k) == nil {
				if cmd != nil {
					if fl := cmd.Flags().Lookup(k); fl != nil && fl.Changed {
						continue
					}
					if fl := cmd.InheritedFlags().Lookup(k); fl != nil && fl.Changed {
						continue
					}
				}
				return nil, fmt.Errorf("invalid null value for %q in config file %q", k, v.ConfigFileUsed())
			}
		}
	}

	if cmd != nil {
		if err := v.BindPFlags(cmd.Flags()); err != nil {
			return nil, fmt.Errorf("failed to bind command flags: %w", err)
		}
		if err := v.BindPFlags(cmd.InheritedFlags()); err != nil {
			return nil, fmt.Errorf("failed to bind inherited flags: %w", err)
		}
	}

	// Re-apply logger settings honoring full flag > env > config > default precedence.
	vVerbose, err := getStrictBool(v, "verbose")
	if err != nil {
		return nil, err
	}
	vLogFormat, err := getStrictString(v, "log-format")
	if err != nil {
		return nil, err
	}
	if err := configureLogger(vVerbose, vLogFormat); err != nil {
		return nil, err
	}
	if used := v.ConfigFileUsed(); used != "" {
		logger.Info("loaded config file", "path", used)
	}

	return v, nil
}

// Strict typed accessors reject malformed YAML/env types (e.g. a YAML sequence for
// listen-address, bare numeric cache-ttl without units, or "invalid" for port/bool).
func getStrictString(v *viper.Viper, key string) (string, error) {
	raw := v.Get(key)
	if raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("invalid %q value %v (type %T): expected string", key, raw, raw)
	}
	return s, nil
}

func getStrictInt(v *viper.Viper, key string, minVal, maxVal int) (int, error) {
	raw := v.Get(key)
	if raw == nil {
		return 0, fmt.Errorf("missing required integer option %q", key)
	}
	var out int
	switch val := raw.(type) {
	case int:
		out = val
	case int64:
		out = int(val)
	case uint64:
		out = int(val)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil {
			return 0, fmt.Errorf("invalid %q value %q: expected integer (%w)", key, val, err)
		}
		out = parsed
	default:
		return 0, fmt.Errorf("invalid %q value %v (type %T): expected integer", key, raw, raw)
	}
	if out < minVal || out > maxVal {
		return 0, fmt.Errorf("invalid %q value %d: must be between %d and %d", key, out, minVal, maxVal)
	}
	return out, nil
}

func getStrictDuration(v *viper.Viper, key string) (time.Duration, error) {
	raw := v.Get(key)
	if raw == nil {
		return 0, nil
	}
	var out time.Duration
	switch val := raw.(type) {
	case time.Duration:
		out = val
	case int:
		if val != 0 {
			return 0, fmt.Errorf("invalid %q value %d: nonzero duration must include a unit (e.g. \"%ds\")", key, val, val)
		}
		out = 0
	case int64:
		if val != 0 {
			return 0, fmt.Errorf("invalid %q value %d: nonzero duration must include a unit (e.g. \"%ds\")", key, val, val)
		}
		out = 0
	case string:
		parsed, err := time.ParseDuration(strings.TrimSpace(val))
		if err != nil {
			return 0, fmt.Errorf("invalid %q value %q: expected Go duration with unit (e.g. 1s, 500ms, 0s)", key, val)
		}
		out = parsed
	default:
		return 0, fmt.Errorf("invalid %q value %v (type %T): expected duration string (e.g. 1s)", key, raw, raw)
	}
	if out < 0 {
		return 0, fmt.Errorf("invalid %q value %s: must be non-negative", key, out)
	}
	return out, nil
}

func getStrictBool(v *viper.Viper, key string) (bool, error) {
	raw := v.Get(key)
	if raw == nil {
		return false, nil
	}
	switch val := raw.(type) {
	case bool:
		return val, nil
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(val))
		if err != nil {
			return false, fmt.Errorf("invalid %q value %q: expected boolean (true/false)", key, val)
		}
		return parsed, nil
	default:
		return false, fmt.Errorf("invalid %q value %v (type %T): expected boolean", key, raw, raw)
	}
}
