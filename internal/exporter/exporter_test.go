package exporter

import (
	"context"
	"os"
	"runtime"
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
	"github.com/xykong/macos-sensor-exporter/internal/selfobs"
	"github.com/xykong/macos-sensor-exporter/internal/smc"
	"github.com/xykong/macos-sensor-exporter/internal/storage"
	"github.com/xykong/macos-sensor-exporter/internal/thermal"
)

type fakeCollector struct {
	name  string
	calls atomic.Int64
	delay time.Duration
}

func (f *fakeCollector) Name() string         { return f.name }
func (f *fakeCollector) DefaultEnabled() bool { return true }
func (f *fakeCollector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	ftst := false
	snap.FanForce = &ftst
	snap.Readings = append(snap.Readings,
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_pcore_tp1i", Key: "Tp1i", Value: 52.5, Unit: model.UnitCelsius, LegacyID: "CPU Performance Core 1"},
		model.Reading{Category: model.CategoryPower, Source: "smc", Group: "system", Sensor: "system_total", Key: "PSTR", Value: 18.4, Unit: model.UnitWatts, LegacyID: "System Total"},
		model.Reading{Category: model.CategoryVoltage, Source: "smc", Group: "system", Sensor: "dc_in", Key: "VD0R", Value: 12.1, Unit: model.UnitVolts, LegacyID: "DC In"},
		model.Reading{Category: model.CategoryCurrent, Source: "hid", Group: "pmu", Sensor: "pmu_ibuck1", Key: "PMU ibuck1", Value: 1.5, Unit: model.UnitAmperes, LegacyID: "PMU ibuck1"},
		// Intentional duplicate to verify deduplication never panics or breaks registry.
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_pcore_tp1i", Key: "Tp1i", Value: 52.5, Unit: model.UnitCelsius, LegacyID: "CPU Performance Core 1"},
	)
	snap.Fans = append(snap.Fans, model.FanReading{
		Index: 1, CurrentRPM: 0, MinRPM: 1000, MaxRPM: 5000, TargetRPM: 1000,
		HasMin: true, HasMax: true, HasTarget: true, Mode: "auto",
	})
	snap.Thermal = model.ThermalInfo{Available: true, Level: 0, LevelName: "nominal"}
	snap.GPUs = append(snap.GPUs, model.GPUInfo{
		Index: 0, Model: "Apple M5 Max", DeviceUtilization: 0.25, RendererUtilization: 0.2, TilerUtilization: 0.1,
		AllocatedMemoryBytes: 1024 * 1024 * 512, InUseMemoryBytes: 1024 * 1024 * 128, RecoveryCount: 0,
		HasDeviceUtilization: true, HasRendererUtil: true, HasTilerUtil: true,
		HasAllocatedMemory: true, HasInUseMemory: true, HasRecoveryCount: true,
	})
	snap.Battery = model.BatteryInfo{
		Present: true, ExternalConnected: true, IsCharging: false, FullyCharged: true,
		CycleCount: 142, DesignCycleCount: 1000, HealthRatio: 0.85, ChargeRatio: 0.99,
		TemperatureCelsius: 32.0, PowerWatts: 5.2, AdapterWatts: 90, AdapterVolts: 20, AdapterAmperes: 4.5,
		HasTemperature: true, HasAdapter: true,
	}
	snap.Storage = append(snap.Storage, model.StorageDeviceInfo{
		Device: "disk0", Model: "APPLE SSD AP2048Z", HasIOStats: true,
		BytesReadTotal: 1000, BytesWrittenTotal: 2000, OpsReadTotal: 10, OpsWrittenTotal: 20,
		ErrorsReadTotal: 0, ErrorsWrittenTotal: 0, RetriesReadTotal: 0, RetriesWrittenTotal: 0,
		HasSMART: true, TemperatureCelsius: 41.0, AvailableSpareRatio: 1.0, SpareThresholdRatio: 0.99,
		PercentageUsedRatio: 0.09, CriticalWarning: 0, MediaErrorsTotal: 0,
		DataBytesReadTotal: 512000, DataBytesWrittenTotal: 1024000, PowerOnHoursTotal: 100, UnsafeShutdownsTotal: 2,
	})
	snap.IOReport = model.IOReportData{
		Available: true,
		Energy: []model.IOReportEnergyChannel{
			{Subsystem: "gpu", Channel: "gpu_energy", EnergyJoules: 123.4, PowerWatts: 1.2, HasPower: true, Active: true},
		},
		Throttle: model.IOReportThrottleInfo{Available: true, UVWarnInstances: 0, UVWarnActive: 0, CLTMStatesCount: 17, CLTMNonZero: false},
	}
	snap.GUISession = model.GUISessionInfo{Available: true, Active: true, ConsoleUser: "animal", OnConsole: true, LoginDone: true}
	snap.Self = model.SelfStats{Available: true, MachPortCount: 42, ResidentMemoryBytes: 24 * 1024 * 1024}
	return 2, nil
}

func TestV2MetricsPassPromlintZeroWarnings(t *testing.T) {
	fc := &fakeCollector{name: "fake"}
	eng := NewEngine([]model.Collector{fc}, 0, nil)
	defer eng.Close()

	reg := prometheus.NewRegistry()
	col := NewPrometheusCollector(eng, MetricsModeV2, BuildInfo{
		Version: "2.0.0-test", Commit: "abc1234", Date: "2026-12-15", GoVersion: runtime.Version(),
	})
	reg.MustRegister(col)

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

func TestLegacyAndBothModesGatherWithoutCollision(t *testing.T) {
	for _, mode := range []MetricsMode{MetricsModeLegacy, MetricsModeBoth} {
		t.Run(string(mode), func(t *testing.T) {
			fc := &fakeCollector{name: "fake"}
			eng := NewEngine([]model.Collector{fc}, 0, nil)
			defer eng.Close()

			reg := prometheus.NewRegistry()
			reg.MustRegister(NewPrometheusCollector(eng, mode, BuildInfo{Version: "2.0.0-test"}))

			mfs, err := reg.Gather()
			if err != nil {
				t.Fatalf("Gather failed for mode=%s: %v", mode, err)
			}
			if len(mfs) == 0 {
				t.Fatalf("expected non-empty metric families for mode=%s", mode)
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
			snap, _ := eng.CollectSnapshot(context.Background())
			if snap == nil || len(snap.Readings) == 0 {
				t.Errorf("unexpected empty snapshot")
			}
		}()
	}
	wg.Wait()

	if got := fc.calls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced scrape across %d concurrent callers, got %d", workers, got)
	}
}

func TestLiveDarwinCollectorsPassPromlint(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("skipping live hardware test outside local macOS")
	}

	cols := []model.Collector{
		smc.NewCollector(false),
		hid.NewCollector(false),
		thermal.NewCollector(),
		gpu.NewCollector(),
		battery.NewCollector(),
		storage.NewCollector(),
		ioreport.NewCollector(),
		gui.NewCollector(),
		selfobs.NewCollector(),
	}
	eng := NewEngine(cols, 0, nil)
	defer eng.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(NewPrometheusCollector(eng, MetricsModeV2, BuildInfo{
		Version: "2.0.0-live", Commit: "test", Date: "2026-12-15", GoVersion: runtime.Version(),
	}))

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("live Gather failed: %v", err)
	}
	t.Logf("live Gather produced %d metric families", len(mfs))

	problems, err := testutil.GatherAndLint(reg)
	if err != nil {
		t.Fatalf("live GatherAndLint failed: %v", err)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			t.Errorf("live promlint violation: metric=%s text=%s", p.Metric, p.Text)
		}
	}
}

func TestPerCollectorZeroMachPortLeak(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("skipping live Mach port leak test outside local macOS")
	}

	selfCol := selfobs.NewCollector()
	readPorts := func() uint64 {
		var s model.Snapshot
		_, _ = selfCol.Collect(context.Background(), &s)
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
		gui.NewCollector(),
	}

	for _, c := range cols {
		t.Run(c.Name(), func(t *testing.T) {
			if cl, ok := c.(Closer); ok {
				defer cl.Close()
			}
			// Warmup 2 calls for one-time framework/XPC initialization.
			for range 2 {
				var s model.Snapshot
				_, _ = c.Collect(context.Background(), &s)
			}
			before := readPorts()
			const iters = 20
			for range iters {
				var s model.Snapshot
				_, _ = c.Collect(context.Background(), &s)
			}
			after := readPorts()
			delta := int64(after) - int64(before)
			t.Logf("collector=%s ports_before=%d ports_after=%d delta=%+d over %d scrapes", c.Name(), before, after, delta, iters)
			if delta > 4 {
				t.Errorf("collector %q leaked Mach ports: before=%d after=%d delta=%+d over %d scrapes", c.Name(), before, after, delta, iters)
			}
		})
	}
}
