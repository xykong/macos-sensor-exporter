package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func newTestStartCmd() *cobra.Command {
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
	if got := v1.GetString("listen-address"); got != "127.0.0.1:19001" {
		t.Fatalf("file listen-address = %q, want 127.0.0.1:19001", got)
	}
	if got := v1.GetString("metrics-mode"); got != "legacy" {
		t.Fatalf("file metrics-mode = %q, want legacy", got)
	}
	if got := v1.GetDuration("cache-ttl"); got != 3*time.Second {
		t.Fatalf("file cache-ttl = %s, want 3s", got)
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
	if got := v2.GetString("listen-address"); got != "127.0.0.1:19009" {
		t.Fatalf("env MACOS_SENSOR_LISTEN_ADDRESS ignored: got %q, want 127.0.0.1:19009", got)
	}
	if got := v2.GetString("metrics-mode"); got != "both" {
		t.Fatalf("env MACOS_SENSOR_METRICS_MODE ignored: got %q, want both", got)
	}
	if got := v2.GetDuration("cache-ttl"); got != 5*time.Second {
		t.Fatalf("env MACOS_SENSOR_CACHE_TTL ignored: got %s, want 5s", got)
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
	if got := v3.GetString("listen-address"); got != "127.0.0.1:19999" {
		t.Fatalf("flag listen-address = %q, want 127.0.0.1:19999", got)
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
