package exporter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/xykong/macos-sensor-exporter/internal/battery"
	"github.com/xykong/macos-sensor-exporter/internal/gpu"
	"github.com/xykong/macos-sensor-exporter/internal/gui"
	"github.com/xykong/macos-sensor-exporter/internal/hid"
	"github.com/xykong/macos-sensor-exporter/internal/ioreport"
	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
	"github.com/xykong/macos-sensor-exporter/internal/selfobs"
	"github.com/xykong/macos-sensor-exporter/internal/smc"
	"github.com/xykong/macos-sensor-exporter/internal/storage"
	"github.com/xykong/macos-sensor-exporter/internal/thermal"
)

type fakeCollector struct {
	name  string
	calls atomic.Int64
	delay time.Duration
	fn    func(ctx context.Context, snap *model.Snapshot) (uint64, error)
}

func (f *fakeCollector) Name() string         { return f.name }
func (f *fakeCollector) DefaultEnabled() bool { return true }
func (f *fakeCollector) Collect(ctx context.Context, snap *model.Snapshot) (uint64, error) {
	f.calls.Add(1)
	if f.fn != nil {
		return f.fn(ctx, snap)
	}
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	ftst := false
	snap.FanForce = &ftst
	snap.HasFanCount = true
	snap.FanCount = 2
	snap.Readings = append(snap.Readings,
		// Real M5 key-pair that previously caused legacy HELP conflicts (GPU Tg0C vs GPU Tg1c)
		// plus a genuine same-index key collision (GPU Tg0c) and an invalid UTF-8 hardware key.
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_tp_tp1i", Key: "Tp1i", Value: 52.5, Unit: model.UnitCelsius, LegacyID: "CPU Thermal Tp1i"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "gpu", Sensor: "gpu_tg0c", Key: "Tg0C", Value: 48.0, Unit: model.UnitCelsius, LegacyID: "GPU Tg0C"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "gpu", Sensor: "gpu_tg1c", Key: "Tg1c", Value: 49.0, Unit: model.UnitCelsius, LegacyID: "GPU Tg1c"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "gpu", Sensor: "gpu_tg0c_alt", Key: "Tg0c", Value: 48.5, Unit: model.UnitCelsius, LegacyID: "GPU Tg0c"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "other", Sensor: "smc_bad", Key: string([]byte{0xff, 0xfe, 'A', 'B'}), Value: 41.0, Unit: model.UnitCelsius, LegacyID: "Temperature \xff\xfeAB"},
		model.Reading{Category: model.CategoryPower, Source: "smc", Group: "system", Sensor: "system_total", Key: "PSTR", Value: 18.4, Unit: model.UnitWatts, LegacyID: "System Total"},
		model.Reading{Category: model.CategoryVoltage, Source: "smc", Group: "system", Sensor: "dc_in", Key: "VD0R", Value: 12.1, Unit: model.UnitVolts, LegacyID: "DC In"},
		model.Reading{Category: model.CategoryCurrent, Source: "hid", Group: "pmu", Sensor: "pmu_ibuck1", Key: "PMU ibuck1", Value: 1.5, Unit: model.UnitAmperes, LegacyID: "PMU ibuck1"},
		// Intentional exact duplicate to verify deduplication never panics or breaks registry.
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_tp_tp1i", Key: "Tp1i", Value: 52.5, Unit: model.UnitCelsius, LegacyID: "CPU Thermal Tp1i"},
	)
	// Fan 1: stopped fan with valid 0 RPM current, 0 min, 0 target.
	// Fan 2: missing F1Ac (HasCurrent=false) — must NOT emit fake 0 RPM!
	snap.Fans = append(snap.Fans,
		model.FanReading{
			Index: 1, CurrentRPM: 0, MinRPM: 0, MaxRPM: 5000, TargetRPM: 0,
			HasCurrent: true, HasMin: true, HasMax: true, HasTarget: true, Mode: "auto",
		},
		model.FanReading{
			Index: 2, CurrentRPM: 0, MinRPM: 1000, MaxRPM: 3600,
			HasCurrent: false, HasMin: true, HasMax: true, HasTarget: false, Mode: "",
		},
	)
	snap.Thermal = model.ThermalInfo{Available: true, Level: 0, LevelName: "nominal"}
	snap.GPUs = append(snap.GPUs, model.GPUInfo{
		ID: "1000004a2", Index: 0, Model: "Apple M5 Max", DeviceUtilization: 0.25, RendererUtilization: 0.2, TilerUtilization: 0.1,
		AllocatedMemoryBytes: 1024 * 1024 * 512, InUseMemoryBytes: 1024 * 1024 * 128, RecoveryCount: 0,
		HasDeviceUtilization: true, HasRendererUtil: true, HasTilerUtil: true,
		HasAllocatedMemory: true, HasInUseMemory: true, HasRecoveryCount: true,
	})
	snap.Battery = model.BatteryInfo{
		Present: true, ExternalConnected: true, IsCharging: false, FullyCharged: true,
		CycleCount: 142, DesignCycleCount: 1000, HealthRatio: 0.85, ChargeRatio: 0.99,
		TemperatureCelsius: 36.29, PowerWatts: 5.2, AdapterWatts: 90, AdapterVolts: 20, AdapterAmperes: 4.5,
		HasExternalConnected: true, HasIsCharging: true, HasCycleCount: true, HasDesignCycleCount: true,
		HasHealthRatio: true, HasChargeRatio: true, HasTemperature: true, HasPower: true, HasAdapter: true,
	}
	snap.Storage = append(snap.Storage, model.StorageDeviceInfo{
		ID: "100000512", Device: "disk0", Model: "APPLE SSD AP2048Z",
		HasIOStats: true, HasBytesRead: true, HasBytesWritten: true,
		HasOpsRead: true, HasOpsWritten: true, HasErrorsRead: true, HasErrorsWritten: true,
		HasRetriesRead: true, HasRetriesWritten: true,
		BytesReadTotal: 1000, BytesWrittenTotal: 2000, OpsReadTotal: 10, OpsWrittenTotal: 20,
		ErrorsReadTotal: 0, ErrorsWrittenTotal: 0, RetriesReadTotal: 0, RetriesWrittenTotal: 0,
		HasSMART: true, HasSMARTTemperature: true, TemperatureCelsius: 41.0, AvailableSpareRatio: 1.0,
		SpareThresholdRatio: 0.99, PercentageUsedRatio: 0.09, CriticalWarning: 0, MediaErrorsTotal: 0,
		DataBytesReadTotal: 512000, DataBytesWrittenTotal: 1024000, PowerOnHoursTotal: 100, UnsafeShutdownsTotal: 2,
	})
	snap.IOReport = model.IOReportData{
		Available: true,
		Energy: []model.IOReportEnergyChannel{
			{Subsystem: "gpu", Channel: "gpu_energy", EnergyJoules: 123.4, PowerWatts: 1.2, HasPower: true, Active: true},
		},
		Throttle: model.IOReportThrottleInfo{
			Available: true, HasUVWarnInstances: true, HasUVWarnActive: true, HasCLTM: true, HasCLTMInterval: true,
			UVWarnInstances: 0, UVWarnActive: 0, CLTMStatesCount: 17, CLTMThrottledTicks: 10, CLTMIntervalActive: false,
		},
	}
	snap.GUISession = model.GUISessionInfo{
		Available: true, Active: true, ConsoleUser: "animal", ConsoleUID: 501,
		HasConsoleUser: true, ExportUser: false, HasCGSession: false, OnConsole: false, LoginDone: false,
	}
	snap.Self = model.SelfStats{Available: true, MachPortCount: 42, ResidentMemoryBytes: 24 * 1024 * 1024}
	return 2, nil
}

func TestV2MetricsPassPedanticRegistryAndPromlintZeroWarnings(t *testing.T) {
	fc := &fakeCollector{name: "fake"}
	eng := NewEngine([]model.Collector{fc}, 0, nil)
	defer eng.Close()

	reg := prometheus.NewPedanticRegistry()
	if err := RegisterCollectors(reg, eng, MetricsModeV2, BuildInfo{
		Version: "2.0.0-test", Commit: "abc1234", Date: "2026-12-15", GoVersion: runtime.Version(),
	}); err != nil {
		t.Fatalf("RegisterCollectors(v2) failed: %v", err)
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("pedantic Gather(v2) failed: %v", err)
	}

	// Verify Fan 1 stopped (0 RPM) emitted, Fan 2 missing current omitted, GUI LaunchDaemon CGSession omitted,
	// and GUI username not exported when ExportUser=false.
	foundFan1Cur := false
	foundFan2Cur := false
	for _, mf := range mfs {
		switch mf.GetName() {
		case "macos_sensor_fan_rpm":
			for _, m := range mf.GetMetric() {
				var fan, kind string
				for _, lp := range m.GetLabel() {
					if lp.GetName() == "fan" {
						fan = lp.GetValue()
					}
					if lp.GetName() == "kind" {
						kind = lp.GetValue()
					}
				}
				if fan == "1" && kind == "current" {
					foundFan1Cur = true
				}
				if fan == "2" && kind == "current" {
					foundFan2Cur = true
				}
			}
		case "macos_gui_session_on_console", "macos_gui_session_login_done":
			t.Errorf("unexpected Quartz CGSession metric %s when HasCGSession=false", mf.GetName())
		case "macos_gui_session_user_info":
			t.Errorf("unexpected GUI username export when ExportUser=false")
		}
	}
	if !foundFan1Cur {
		t.Errorf("expected Fan 1 valid 0 RPM current speed to be emitted")
	}
	if foundFan2Cur {
		t.Errorf("expected Fan 2 missing F1Ac current speed to be omitted")
	}

	problems, err := testutil.GatherAndLint(reg)
	if err != nil {
		t.Fatalf("GatherAndLint failed: %v", err)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			t.Errorf("promlint violation: metric=%s text=%s", p.Metric, p.Text)
		}
	}
}

// TestLegacyAndBothModesPassPedanticRegistry verifies #7, #17, #20, #21:
// real M5 keys (Tg0C/Tg1c/Tg0c), non-UTF-8 keys, 1-based fans, and battery
// all gather cleanly on prometheus.NewPedanticRegistry() in legacy and both modes.
func TestLegacyAndBothModesPassPedanticRegistry(t *testing.T) {
	for _, mode := range []MetricsMode{MetricsModeLegacy, MetricsModeBoth} {
		t.Run(string(mode), func(t *testing.T) {
			fc := &fakeCollector{name: "fake"}
			eng := NewEngine([]model.Collector{fc}, 500*time.Millisecond, nil)
			defer eng.Close()

			reg := prometheus.NewPedanticRegistry()
			if err := RegisterCollectors(reg, eng, mode, BuildInfo{Version: "2.0.0-test"}); err != nil {
				t.Fatalf("RegisterCollectors(%s) failed: %v", mode, err)
			}

			mfs, err := reg.Gather()
			if err != nil {
				t.Fatalf("pedantic Gather failed for mode=%s: %v", mode, err)
			}
			if len(mfs) == 0 {
				t.Fatalf("expected non-empty metric families for mode=%s", mode)
			}

			names := make(map[string]int, len(mfs))
			for _, mf := range mfs {
				names[mf.GetName()] = len(mf.GetMetric())
			}
			if names["sensor_gpu_tgc_celsius"] < 3 {
				t.Errorf("expected Tg0C, Tg1c, and colliding Tg0c preserved in sensor_gpu_tgc_celsius, got %d", names["sensor_gpu_tgc_celsius"])
			}
			if names["sensor_fans_fan_count"] != 1 {
				t.Errorf("expected legacy sensor_fans_fan_count, got %d", names["sensor_fans_fan_count"])
			}
			if names["sensor_fan_current_speed_rpm"] != 1 {
				t.Errorf("expected only Fan 1 valid current speed in legacy mode, got %d", names["sensor_fan_current_speed_rpm"])
			}
			if names["sensor_battery_battery_count"] != 1 || names["sensor_battery_battery_temperature_celsius"] != 1 {
				t.Errorf("expected legacy battery metrics when battery is present, got count=%d temp=%d",
					names["sensor_battery_battery_count"], names["sensor_battery_battery_temperature_celsius"])
			}
		})
	}
}

func TestSingleflightCoalescesConcurrentScrapes(t *testing.T) {
	fc := &fakeCollector{name: "slow", delay: 80 * time.Millisecond}
	eng := NewEngine([]model.Collector{fc}, 500*time.Millisecond, nil)
	defer eng.Close()

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			pub, err := eng.CollectSnapshot(context.Background())
			if err != nil || pub == nil || len(pub.Snapshot.Readings) == 0 {
				t.Errorf("unexpected error=%v pub=%v", err, pub)
			}
		}()
	}
	wg.Wait()

	if got := fc.calls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced scrape across %d concurrent callers, got %d", workers, got)
	}
}

// TestCanceledWaiterDoesNotAbortSharedFlight verifies #3 and #28:
// Caller 1 cancels mid-flight while Caller 2 survives and receives the valid snapshot.
func TestCanceledWaiterDoesNotAbortSharedFlight(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	fc := &fakeCollector{
		name: "blocking",
		fn: func(ctx context.Context, snap *model.Snapshot) (uint64, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
			snap.Readings = append(snap.Readings, model.Reading{
				Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_tp_tp01", Key: "Tp01", Value: 50.0, Unit: model.UnitCelsius,
			})
			return 0, nil
		},
	}

	eng := NewEngine([]model.Collector{fc}, time.Second, nil)
	defer eng.Close()

	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, err := eng.CollectSnapshot(ctx1)
		errCh1 <- err
	}()

	<-started

	// Join Caller 2 onto the same flight.
	resCh2 := make(chan *PublishedSnapshot, 1)
	errCh2 := make(chan error, 1)
	go func() {
		pub, err := eng.CollectSnapshot(context.Background())
		resCh2 <- pub
		errCh2 <- err
	}()

	// Give Caller 2 a moment to attach to the singleflight channel, then cancel Caller 1.
	time.Sleep(25 * time.Millisecond)
	cancel1()

	if err := <-errCh1; err == nil {
		t.Fatalf("expected Caller 1 to observe context cancellation")
	}

	// Release the shared acquisition; Caller 2 must still receive a complete snapshot.
	close(release)
	pub2 := <-resCh2
	err2 := <-errCh2
	if err2 != nil || pub2 == nil || pub2.Generation != 1 || len(pub2.Snapshot.Readings) != 1 {
		t.Fatalf("Caller 2 should succeed despite Caller 1 canceling: pub=%+v err=%v", pub2, err2)
	}
	if fc.calls.Load() != 1 {
		t.Fatalf("expected single hardware acquisition, got %d", fc.calls.Load())
	}
}

type closableCollector struct {
	name        string
	started     chan struct{}
	unblock     chan struct{}
	ignoreCtx   bool
	closedCount atomic.Int64
	inFlight    atomic.Int64
	closeWhile  atomic.Bool
}

func (c *closableCollector) Name() string         { return c.name }
func (c *closableCollector) DefaultEnabled() bool { return true }
func (c *closableCollector) Collect(ctx context.Context, _ *model.Snapshot) (uint64, error) {
	c.inFlight.Add(1)
	defer c.inFlight.Add(-1)
	select {
	case <-c.started:
	default:
		close(c.started)
	}
	if c.ignoreCtx {
		<-c.unblock
		return 0, nil
	}
	select {
	case <-c.unblock:
		return 0, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func (c *closableCollector) Close() {
	if c.inFlight.Load() > 0 {
		c.closeWhile.Store(true)
	}
	c.closedCount.Add(1)
}

// TestBoundedShutdownDrainsAndNeverClosesWhileInFlight verifies #4.
func TestBoundedShutdownDrainsAndNeverClosesWhileInFlight(t *testing.T) {
	t.Run("drains_cleanly_before_close", func(t *testing.T) {
		col := &closableCollector{name: "ioreport", started: make(chan struct{}), unblock: make(chan struct{})}
		eng := NewEngine([]model.Collector{col}, 0, nil)

		done := make(chan error, 1)
		go func() {
			_, err := eng.CollectSnapshot(context.Background())
			done <- err
		}()
		<-col.started

		if err := eng.CloseWithTimeout(time.Second); err != nil {
			t.Fatalf("CloseWithTimeout should drain cleanly on ctx-respecting collector: %v", err)
		}
		if err := <-done; err == nil {
			t.Fatalf("canceled acquisition should return error")
		}
		if col.closeWhile.Load() {
			t.Fatalf("Close() ran while collector was still in flight")
		}
		if col.closedCount.Load() != 1 {
			t.Fatalf("expected Close() called once, got %d", col.closedCount.Load())
		}
	})

	t.Run("bounded_return_on_blocked_native_call", func(t *testing.T) {
		col := &closableCollector{name: "ioreport", started: make(chan struct{}), unblock: make(chan struct{}), ignoreCtx: true}
		eng := NewEngine([]model.Collector{col}, 0, nil)

		go func() { _, _ = eng.CollectSnapshot(context.Background()) }()
		<-col.started

		start := time.Now()
		err := eng.CloseWithTimeout(120 * time.Millisecond)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected timeout error when native call is blocked")
		}
		if elapsed > 600*time.Millisecond {
			t.Fatalf("CloseWithTimeout took too long: %s", elapsed)
		}
		if col.closeWhile.Load() {
			t.Fatalf("Close() must never run while native call is still executing")
		}

		// Unblock native call and verify deferred Close() runs strictly afterward.
		close(col.unblock)
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if col.closedCount.Load() == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if col.closedCount.Load() != 1 || col.closeWhile.Load() {
			t.Fatalf("expected deferred Close() strictly after unblock, closed=%d while=%v", col.closedCount.Load(), col.closeWhile.Load())
		}
	})
}

func TestValidateMetricsPathAndStrictRouting(t *testing.T) {
	for _, bad := range []string{"", "metrics", "/", "/healthz", "/metrics?a=1", "/metrics#x", "/a//b", "/metrics/../x", "/metrics foo"} {
		if err := ValidateMetricsPath(bad); err == nil {
			t.Errorf("ValidateMetricsPath(%q) expected error, got nil", bad)
		}
	}
	for _, good := range []string{"/metrics", "/custom/metrics", "/v2/prom"} {
		if err := ValidateMetricsPath(good); err != nil {
			t.Errorf("ValidateMetricsPath(%q) unexpected error: %v", good, err)
		}
	}

	eng := NewEngine([]model.Collector{&fakeCollector{name: "fake"}}, 0, nil)
	defer eng.Close()

	h, _, err := NewHTTPHandler(eng, ServerConfig{
		MetricsPath: "/metrics",
		MetricsMode: MetricsModeV2,
		Build:       BuildInfo{Version: "2.0.0-test"},
	})
	if err != nil {
		t.Fatalf("NewHTTPHandler failed: %v", err)
	}

	// Unknown mistyped path must return 404, NOT HTML 200.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metricz", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /metricz returned %d, want 404", rec.Code)
	}

	// Exact root returns 200 HTML.
	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "/metrics") {
		t.Fatalf("GET / returned %d body=%q", recRoot.Code, recRoot.Body.String())
	}
}

func TestLiveDarwinCollectorsPassPedanticAndPromlint(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("skipping live hardware test outside local macOS")
	}

	for _, mode := range []MetricsMode{MetricsModeV2, MetricsModeBoth} {
		t.Run(string(mode), func(t *testing.T) {
			cols := []model.Collector{
				smc.NewCollector(false),
				hid.NewCollector(false),
				thermal.NewCollector(),
				gpu.NewCollector(),
				battery.NewCollector(),
				storage.NewCollector(),
				ioreport.NewCollector(),
				gui.NewCollector(false),
				selfobs.NewCollector(),
			}
			eng := NewEngine(cols, time.Second, nil)
			defer eng.Close()

			reg := prometheus.NewPedanticRegistry()
			if err := RegisterCollectors(reg, eng, mode, BuildInfo{
				Version: "2.0.0-live", Commit: "test", Date: "2026-12-15", GoVersion: runtime.Version(),
			}); err != nil {
				t.Fatalf("RegisterCollectors(%s) failed: %v", mode, err)
			}

			mfs, err := reg.Gather()
			if err != nil {
				t.Fatalf("live pedantic Gather(%s) failed: %v", mode, err)
			}
			t.Logf("live mode=%s pedantic Gather produced %d metric families", mode, len(mfs))

			if mode == MetricsModeV2 {
				problems, err := testutil.GatherAndLint(reg)
				if err != nil {
					t.Fatalf("live GatherAndLint failed: %v", err)
				}
				for _, p := range problems {
					t.Errorf("live promlint violation: metric=%s text=%s", p.Metric, p.Text)
				}
			}
		})
	}
}

func TestPerCollectorZeroMachPortLeak(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("skipping live Mach port leak test outside local macOS")
	}

	hw := platform.Detect()
	selfCol := selfobs.NewCollector()
	readPorts := func() uint64 {
		var s model.Snapshot
		if _, err := selfCol.Collect(context.Background(), &s); err != nil {
			t.Fatalf("selfobs failed: %v", err)
		}
		return s.Self.MachPortCount
	}

	cols := []model.Collector{
		smc.NewCollector(false),
		hid.NewCollector(false),
		thermal.NewCollector(),
		gpu.NewCollector(),
		battery.NewCollector(),
		storage.NewCollector(),
		ioreport.NewCollector(),
		gui.NewCollector(false),
	}

	for _, c := range cols {
		t.Run(c.Name(), func(t *testing.T) {
			if cl, ok := c.(Closer); ok {
				defer cl.Close()
			}
			// Warmup 2 calls with REAL platform.Detect() metadata so Apple Silicon / Intel paths run authentically.
			for range 2 {
				s := model.Snapshot{Hardware: hw}
				if _, err := c.Collect(context.Background(), &s); err != nil {
					if c.Name() == "ioreport" && !platform.Family(hw.Family).IsAppleSilicon() {
						t.Skipf("ioreport unsupported on %s: %v", hw.Family, err)
					}
					t.Fatalf("collector %q warmup failed: %v", c.Name(), err)
				}
			}
			before := readPorts()
			const iters = 20
			for range iters {
				s := model.Snapshot{Hardware: hw}
				if _, err := c.Collect(context.Background(), &s); err != nil {
					t.Fatalf("collector %q failed during leak check: %v", c.Name(), err)
				}
			}
			after := readPorts()
			delta := int64(after) - int64(before)
			t.Logf("collector=%s family=%s ports_before=%d ports_after=%d delta=%+d over %d scrapes",
				c.Name(), hw.Family, before, after, delta, iters)
			if delta > 4 {
				t.Errorf("collector %q leaked Mach ports: before=%d after=%d delta=%+d over %d scrapes", c.Name(), before, after, delta, iters)
			}
		})
	}
}

// TestRepeatedMultiScrapeInProcess exercises repeated full-engine collection inside a single
// process for leaks(1) --atExit verification in scripts/verify_soak.sh.
func TestRepeatedMultiScrapeInProcess(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("skipping live multi-scrape test outside local macOS")
	}

	cols := []model.Collector{
		smc.NewCollector(false),
		hid.NewCollector(false),
		thermal.NewCollector(),
		gpu.NewCollector(),
		battery.NewCollector(),
		storage.NewCollector(),
		ioreport.NewCollector(),
		gui.NewCollector(false),
		selfobs.NewCollector(),
	}
	eng := NewEngine(cols, 0, nil)
	defer eng.Close()

	for i := range 15 {
		pub, err := eng.CollectSnapshot(context.Background())
		if err != nil {
			t.Fatalf("iteration %d failed: %v", i, err)
		}
		if pub.Snapshot == nil || len(pub.Snapshot.Readings) == 0 {
			t.Fatalf("iteration %d yielded empty readings", i)
		}
	}
}
