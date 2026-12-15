package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

func newTestStartCmd() *cobra.Command {
	root := &cobra.Command{Use: "macos-sensor-exporter"}
	root.PersistentFlags().BoolP("verbose", "v", false, "")
	root.PersistentFlags().String("log-format", "text", "")

	c := &cobra.Command{Use: "start"}
	f := c.Flags()
	f.String("listen-address", "", "")
	f.Int("port", 9101, "")
	f.String("pattern", "/metrics", "")
	f.String("metrics-mode", "v2", "")
	f.Duration("cache-ttl", time.Second, "")
	f.String("collectors", "", "")
	f.Bool("collector-ioreport", false, "")
	f.Bool("collector-gui", false, "")
	f.Bool("gui-export-user", false, "")
	f.Bool("smc-discover-all", false, "")
	f.Bool("hid-force", false, "")
	f.Bool("include-go-metrics", false, "")
	root.AddCommand(c)
	return c
}

func TestConfigPrecedenceAndHyphenEnvVars(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	content := []byte("listen-address: 127.0.0.1:19001\nmetrics-mode: legacy\ncache-ttl: 3s\nport: 19002\n")
	if err := os.WriteFile(cfgPath, content, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// 1. Config file overrides defaults.
	c1 := newTestStartCmd()
	v1, err := loadCommandConfig(c1, cfgPath)
	if err != nil {
		t.Fatalf("loadCommandConfig file: %v", err)
	}
	opts1, err := resolveStartOptions(v1)
	if err != nil {
		t.Fatalf("resolveStartOptions file: %v", err)
	}
	if opts1.server.ListenAddress != "127.0.0.1:19001" || opts1.server.MetricsMode != "legacy" || opts1.cacheTTL != 3*time.Second {
		t.Fatalf("unexpected file options: %+v", opts1)
	}

	// 2. MACOS_SENSOR_* hyphen-translated env vars override config file.
	t.Setenv("MACOS_SENSOR_LISTEN_ADDRESS", "127.0.0.1:19009")
	t.Setenv("MACOS_SENSOR_METRICS_MODE", "both")
	t.Setenv("MACOS_SENSOR_CACHE_TTL", "5s")

	c2 := newTestStartCmd()
	v2, err := loadCommandConfig(c2, cfgPath)
	if err != nil {
		t.Fatalf("loadCommandConfig env: %v", err)
	}
	opts2, err := resolveStartOptions(v2)
	if err != nil {
		t.Fatalf("resolveStartOptions env: %v", err)
	}
	if opts2.server.ListenAddress != "127.0.0.1:19009" || opts2.server.MetricsMode != "both" || opts2.cacheTTL != 5*time.Second {
		t.Fatalf("unexpected env options: %+v", opts2)
	}

	// 3. Explicit CLI flag overrides env var.
	c3 := newTestStartCmd()
	if err := c3.Flags().Set("listen-address", "127.0.0.1:19999"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	v3, err := loadCommandConfig(c3, cfgPath)
	if err != nil {
		t.Fatalf("loadCommandConfig flag: %v", err)
	}
	opts3, err := resolveStartOptions(v3)
	if err != nil {
		t.Fatalf("resolveStartOptions flag: %v", err)
	}
	if opts3.server.ListenAddress != "127.0.0.1:19999" {
		t.Fatalf("flag listen-address = %q, want 127.0.0.1:19999", opts3.server.ListenAddress)
	}
}

// TestInvalidYAMLFieldTypesFailFast verifies R11:
// malformed YAML option types fail fast instead of coercing to wildcard listeners or zero values.
func TestInvalidYAMLFieldTypesFailFast(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{"listen_address_list", "listen-address:\n  - 127.0.0.1:9101\n"},
		{"listen_address_null", "listen-address: null\n"},
		{"listen_address_empty_scalar", "listen-address:\n"},
		{"listen_address_bad_syntax", "listen-address: not-a-host-port\n"},
		{"listen_address_empty_port", "listen-address: \"127.0.0.1:\"\n"},
		{"listen_address_zero_port", "listen-address: \":0\"\n"},
		{"listen_address_high_port", "listen-address: \":70000\"\n"},
		{"port_invalid_string", "port: invalid\n"},
		{"port_null", "port: null\n"},
		{"port_out_of_range", "port: 70000\n"},
		{"cache_ttl_malformed", "cache-ttl: notaduration\n"},
		{"cache_ttl_null", "cache-ttl: null\n"},
		{"cache_ttl_bare_integer", "cache-ttl: 5\n"},
		{"cache_ttl_negative", "cache-ttl: -5s\n"},
		{"bool_malformed", "collector-gui: maybe\n"},
		{"bool_null", "collector-gui: null\n"},
		{"log_format_invalid", "log-format: xml\n"},
		{"log_format_null", "log-format: null\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := filepath.Join(t.TempDir(), "bad.yaml")
			if err := os.WriteFile(cfgPath, []byte(tc.yaml), 0o600); err != nil {
				t.Fatalf("write bad config: %v", err)
			}
			c := newTestStartCmd()
			v, err := loadCommandConfig(c, cfgPath)
			if err != nil {
				return // rejected during loadCommandConfig (e.g. bad log-format/verbose)
			}
			if _, err := resolveStartOptions(v); err == nil {
				t.Fatalf("R11 violation: expected error for malformed YAML (%s), got nil", tc.name)
			}
		})
	}
}

func TestUnreadableExplicitConfigFailsFast(t *testing.T) {
	c := newTestStartCmd()
	if _, err := loadCommandConfig(c, "/nonexistent/path/to/macos-sensor-exporter.yaml"); err == nil {
		t.Fatalf("expected error for nonexistent explicit --config, got nil")
	}
}

func TestBuildCollectorsRejectsCommaOnlyList(t *testing.T) {
	for _, bad := range []string{",", " , , ", "unknown_collector"} {
		if _, err := buildCollectors(CollectorOptions{EnabledList: bad}); err == nil {
			t.Errorf("buildCollectors(%q) expected error, got nil", bad)
		}
	}
	cols, err := buildCollectors(CollectorOptions{EnabledList: "smc,thermal"})
	if err != nil || len(cols) != 2 {
		t.Fatalf("buildCollectors(smc,thermal) = (%d, %v), want (2, nil)", len(cols), err)
	}
}

// TestRenderSnapshotTableShowsIOReportChannelID verifies R15b:
// distinct providers normalizing to the same channel name (Rail-1 / Rail 1 -> rail_1)
// remain distinguishable via CHANNEL_ID in table output.
func TestRenderSnapshotTableShowsIOReportChannelID(t *testing.T) {
	snap := &model.Snapshot{
		Hardware: model.HardwareInfo{Model: "Mac17,7", Chip: "Apple M5 Max", Arch: "arm64", OSVersion: "27.2.1", OSBuild: "26B131"},
		IOReport: model.IOReportData{
			Available:     true,
			ResetOverflow: true,
			Energy: []model.IOReportEnergyChannel{
				{Subsystem: "other", Channel: "rail_1", ChannelID: "1111222233334444", EnergyJoules: 5.0, PowerWatts: 1.5, HasPower: true, Active: true},
				{Subsystem: "other", Channel: "rail_1", ChannelID: "aaaabbbbccccdddd", EnergyJoules: 7.0, PowerWatts: 2.5, HasPower: true, Active: true},
			},
		},
	}
	var buf bytes.Buffer
	if err := renderSnapshotTable(&buf, snap); err != nil {
		t.Fatalf("renderSnapshotTable failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"CHANNEL_ID", "1111222233334444", "aaaabbbbccccdddd", "reset_overflow=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("R15b/R13b violation: table output missing %q:\n%s", want, out)
		}
	}
}
