package exporter

import (
	"context"
	"errors"
	"net"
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
	n := f.calls.Add(1)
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
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_tp_tp1i", Key: "Tp1i", Value: 50.0 + float64(n), Unit: model.UnitCelsius, LegacyID: "CPU Thermal Tp1i"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "gpu", Sensor: "gpu_tg0c", Key: "Tg0C", Value: 48.0, Unit: model.UnitCelsius, LegacyID: "GPU Tg0C"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "gpu", Sensor: "gpu_tg1c", Key: "Tg1c", Value: 49.0, Unit: model.UnitCelsius, LegacyID: "GPU Tg1c"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "gpu", Sensor: "gpu_tg0c_alt", Key: "Tg0c", Value: 48.5, Unit: model.UnitCelsius, LegacyID: "GPU Tg0c"},
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "other", Sensor: "smc_bad", Key: string([]byte{0xff, 0xfe, 'A', 'B'}), Value: 41.0, Unit: model.UnitCelsius, LegacyID: "Temperature \xff\xfeAB"},
		model.Reading{Category: model.CategoryPower, Source: "smc", Group: "system", Sensor: "system_total", Key: "PSTR", Value: 18.4, Unit: model.UnitWatts, LegacyID: "System Total"},
		model.Reading{Category: model.CategoryVoltage, Source: "smc", Group: "system", Sensor: "dc_in", Key: "VD0R", Value: 12.1, Unit: model.UnitVolts, LegacyID: "DC In"},
		model.Reading{Category: model.CategoryCurrent, Source: "hid", Group: "pmu", Sensor: "pmu_ibuck1", Key: "PMU ibuck1@1000001", Value: 1.5, Unit: model.UnitAmperes, LegacyID: "PMU ibuck1"},
		// Intentional exact duplicate to verify deduplication never panics or breaks registry.
		model.Reading{Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_tp_tp1i", Key: "Tp1i", Value: 50.0 + float64(n), Unit: model.UnitCelsius, LegacyID: "CPU Thermal Tp1i"},
	)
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
	snap.GPUs = append(snap.GPUs,
		model.GPUInfo{
			ID: "0x1000004a2", HasStableID: true, Index: 0, Model: "Apple M5 Max", DeviceUtilization: 0.25, RendererUtilization: 0.2, TilerUtilization: 0.1,
			AllocatedMemoryBytes: 1024 * 1024 * 512, InUseMemoryBytes: 1024 * 1024 * 128, RecoveryCount: 0,
			HasDeviceUtilization: true, HasRendererUtil: true, HasTilerUtil: true,
			HasAllocatedMemory: true, HasInUseMemory: true, HasRecoveryCount: true,
		},
		// Unstable GPU (HasStableID=false): gauges emitted, counter RecoveryCount omitted (R19).
		model.GPUInfo{
			ID: "idx_1", HasStableID: false, Index: 1, Model: "NoID GPU", DeviceUtilization: 0.1, RecoveryCount: 7,
			HasDeviceUtilization: true, HasRecoveryCount: true,
		},
	)
	snap.Battery = model.BatteryInfo{
		Present: true, ExternalConnected: true, IsCharging: false, FullyCharged: true,
		CycleCount: 142, DesignCycleCount: 1000, HealthRatio: 0.85, ChargeRatio: 0.99,
		TemperatureCelsius: 36.29, PowerWatts: 5.2, AdapterVolts: 20, AdapterAmperes: 4.5,
		HasExternalConnected: true, HasIsCharging: true, HasFullyCharged: true,
		HasCycleCount: true, HasDesignCycleCount: true, HasHealthRatio: true, HasChargeRatio: true,
		HasTemperature: true, HasPower: true,
		// R23: watts absent while volts & amps present -> volts & amps must still emit!
		HasAdapter: true, HasAdapterWatts: false, HasAdapterVolts: true, HasAdapterAmperes: true,
	}
	snap.Storage = append(snap.Storage, model.StorageDeviceInfo{
		ID: "0x100000512", HasStableID: true, Device: "disk0", Model: "APPLE SSD AP2048Z",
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
			UVWarnInstances: 0, UVWarnActive: 0, CLTMStatesCount: 17, CLTMClampStates: 15, CLTMThrottledTicks: 10, CLTMIntervalActive: false,
		},
	}
	snap.GUISession = model.GUISessionInfo{
		Available: true, Active: true, HasConsoleUser: true, ExportUser: false,
		HasCGSession: true, HasOnConsole: true, OnConsole: true, HasLoginDone: false,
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

	foundFan1Cur := false
	foundFan2Cur := false
	foundAdapterVolts := false
	foundAdapterWatts := false
	foundOnConsole := false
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
		case "macos_gpu_recoveries_total":
			// R19: only the GPU with HasStableID=true should emit recovery counter.
			if len(mf.GetMetric()) != 1 {
				t.Errorf("expected 1 GPU recovery counter (stable ID only), got %d", len(mf.GetMetric()))
			}
		case "macos_power_adapter_volts":
			foundAdapterVolts = true
		case "macos_power_adapter_watts":
			foundAdapterWatts = true
		case "macos_gui_session_on_console":
			foundOnConsole = true
		case "macos_gui_session_login_done":
			t.Errorf("R10 violation: unexpected macos_gui_session_login_done when HasLoginDone=false")
		case "macos_gui_session_user_info":
			t.Errorf("unexpected GUI username export when ExportUser=false")
		}
	}
	if !foundFan1Cur || foundFan2Cur {
		t.Errorf("fan current mismatch: fan1=%v fan2=%v", foundFan1Cur, foundFan2Cur)
	}
	if !foundAdapterVolts || foundAdapterWatts {
		t.Errorf("R23 violation: expected adapter volts=true watts=false, got volts=%v watts=%v", foundAdapterVolts, foundAdapterWatts)
	}
	if !foundOnConsole {
		t.Errorf("expected macos_gui_session_on_console when HasOnConsole=true")
	}

	problems, err := testutil.GatherAndLint(reg)
	if err != nil {
		t.Fatalf("GatherAndLint failed: %v", err)
	}
	for _, p := range problems {
		t.Errorf("promlint violation: metric=%s text=%s", p.Metric, p.Text)
	}
}

// TestLegacyAndBothModesPassPedanticRegistry verifies #7, #17, #20, R04, R05:
// real M5 keys, boolean legacy battery_power (0/1), separate battery_power_watt,
// and ZERO generation mismatches across 200 gathers in both mode with cacheTTL==0.
func TestLegacyAndBothModesPassPedanticRegistry(t *testing.T) {
	for _, mode := range []MetricsMode{MetricsModeLegacy, MetricsModeBoth} {
		t.Run(string(mode), func(t *testing.T) {
			fc := &fakeCollector{name: "fake"}
			eng := NewEngine([]model.Collector{fc}, 0, nil)
			defer eng.Close()

			reg := prometheus.NewPedanticRegistry()
			if err := RegisterCollectors(reg, eng, mode, BuildInfo{Version: "2.0.0-test"}); err != nil {
				t.Fatalf("RegisterCollectors(%s) failed: %v", mode, err)
			}

			mfs, err := reg.Gather()
			if err != nil {
				t.Fatalf("pedantic Gather failed for mode=%s: %v", mode, err)
			}

			values := make(map[string]float64, len(mfs))
			counts := make(map[string]int, len(mfs))
			for _, mf := range mfs {
				counts[mf.GetName()] = len(mf.GetMetric())
				if len(mf.GetMetric()) > 0 && mf.GetMetric()[0].GetGauge() != nil {
					values[mf.GetName()] = mf.GetMetric()[0].GetGauge().GetValue()
				}
			}
			if counts["sensor_gpu_tgc_celsius"] < 3 {
				t.Errorf("expected Tg0C, Tg1c, and colliding Tg0c preserved, got %d", counts["sensor_gpu_tgc_celsius"])
			}
			// R04: unverified SMC BNum/BSIn/BATP legacy metrics are omitted rather than fabricated,
			// while measured AppleSmartBattery watts/temp/charge/cycles/health are preserved.
			if counts["sensor_battery_battery_power"] != 0 || counts["sensor_battery_battery_count"] != 0 || counts["sensor_battery_battery_info"] != 0 {
				t.Errorf("R04 violation: fabricated SMC battery metadata should be omitted, got power=%d count=%d info=%d",
					counts["sensor_battery_battery_power"], counts["sensor_battery_battery_count"], counts["sensor_battery_battery_info"])
			}
			if counts["sensor_battery_power_watt"] != 1 || values["sensor_battery_power_watt"] != 5.2 {
				t.Errorf("R04 violation: sensor_battery_power_watt = %v (count=%d), want 5.2",
					values["sensor_battery_power_watt"], counts["sensor_battery_power_watt"])
			}
			if counts["sensor_battery_battery_temperature_celsius"] != 1 {
				t.Errorf("expected sensor_battery_battery_temperature_celsius=1")
			}
		})
	}

	// R05: 200 consecutive pedantic gathers in both mode with cacheTTL=0 MUST execute exactly 200 scrapes
	// and NEVER mix two generations between v2 and legacy series!
	t.Run("both_mode_zero_ttl_single_generation_200x", func(t *testing.T) {
		fc := &fakeCollector{name: "fake"}
		eng := NewEngine([]model.Collector{fc}, 0, nil)
		defer eng.Close()

		reg := prometheus.NewPedanticRegistry()
		if err := RegisterCollectors(reg, eng, MetricsModeBoth, BuildInfo{Version: "2.0.0-test"}); err != nil {
			t.Fatalf("RegisterCollectors(both) failed: %v", err)
		}

		for i := range 200 {
			mfs, err := reg.Gather()
			if err != nil {
				t.Fatalf("gather #%d failed: %v", i, err)
			}
			var v2Val, legVal float64
			foundV2, foundLeg := false, false
			for _, mf := range mfs {
				switch mf.GetName() {
				case "macos_sensor_temperature_celsius":
					for _, m := range mf.GetMetric() {
						for _, lp := range m.GetLabel() {
							if lp.GetName() == "key" && lp.GetValue() == "Tp1i" {
								v2Val = m.GetGauge().GetValue()
								foundV2 = true
							}
						}
					}
				case "sensor_cpu_thermal_tpi_celsius":
					for _, m := range mf.GetMetric() {
						legVal = m.GetGauge().GetValue()
						foundLeg = true
					}
				}
			}
			if !foundV2 || !foundLeg || v2Val != legVal {
				t.Fatalf("R05 generation mismatch on gather #%d: v2=%v (%v) legacy=%v (%v)", i, v2Val, foundV2, legVal, foundLeg)
			}
		}
		if got := fc.calls.Load(); got != 200 {
			t.Fatalf("expected exactly 200 hardware acquisitions for 200 gathers, got %d", got)
		}
	})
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

// TestStuckNativeFlightRejectsPostDeadlineWaitersAndRecovers verifies R03:
// a non-cooperative blocked native call stops accepting new waiters past acquireTimeout,
// starts zero overlapping calls, and automatically recovers once the blocked call exits.
func TestStuckNativeFlightRejectsPostDeadlineWaitersAndRecovers(t *testing.T) {
	started := make(chan struct{})
	unblock := make(chan struct{})
	var blockedOnce atomic.Bool
	var concurrent atomic.Int64
	var maxConcurrent atomic.Int64

	fc := &fakeCollector{
		name: "stuck",
		fn: func(_ context.Context, snap *model.Snapshot) (uint64, error) {
			cur := concurrent.Add(1)
			defer concurrent.Add(-1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			if blockedOnce.CompareAndSwap(false, true) {
				close(started)
				<-unblock
				return 0, nil
			}
			snap.Readings = append(snap.Readings, model.Reading{
				Category: model.CategoryTemperature, Source: "smc", Group: "cpu", Sensor: "cpu_tp_tp01", Key: "Tp01", Value: 45.0, Unit: model.UnitCelsius,
			})
			return 0, nil
		},
	}

	eng := NewEngine([]model.Collector{fc}, 0, nil)
	eng.SetAcquireTimeout(25 * time.Millisecond)
	defer eng.Close()

	h, _, err := NewHTTPHandler(eng, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeV2})
	if err != nil {
		t.Fatalf("NewHTTPHandler failed: %v", err)
	}

	// Start the stuck flight with context.Background(): even the FIRST caller must return
	// DeadlineExceeded promptly at ~25ms instead of hanging until the native call exits (R03)!
	firstErrCh := make(chan error, 1)
	firstStart := time.Now()
	go func() {
		_, err := eng.CollectSnapshot(context.Background())
		firstErrCh <- err
	}()
	<-started

	select {
	case err := <-firstErrCh:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("R03 violation: first caller expected DeadlineExceeded, got %v", err)
		}
		if elapsed := time.Since(firstStart); elapsed > 120*time.Millisecond {
			t.Fatalf("R03 violation: first caller waited too long past 25ms deadline: %s", elapsed)
		}
	case <-time.After(150 * time.Millisecond):
		t.Fatalf("R03 violation: first caller remained hung past flight deadline")
	}

	// While stalled, /healthz MUST return HTTP 503 STALLED so supervisor can restart!
	recStalled := httptest.NewRecorder()
	h.ServeHTTP(recStalled, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recStalled.Code != http.StatusServiceUnavailable {
		t.Fatalf("R03 violation: /healthz returned %d while stalled, want 503", recStalled.Code)
	}

	// Fire 20 additional callers across waves: immediate DeadlineExceeded, zero overlapping calls.
	for i := range 20 {
		start := time.Now()
		_, err := eng.CollectSnapshot(context.Background())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("wave #%d expected immediate DeadlineExceeded, got %v", i, err)
		}
		if elapsed := time.Since(start); elapsed > 20*time.Millisecond {
			t.Fatalf("wave #%d blocked instead of rejecting immediately: %s", i, elapsed)
		}
	}
	if maxConcurrent.Load() != 1 {
		t.Fatalf("overlapping native C calls detected: maxConcurrent=%d", maxConcurrent.Load())
	}

	// Unblock stuck native call; /healthz returns 200 OK and subsequent scrape recovers automatically!
	close(unblock)
	deadline := time.Now().Add(time.Second)
	var pub *PublishedSnapshot
	for time.Now().Before(deadline) {
		pub, err = eng.CollectSnapshot(context.Background())
		if err == nil && pub != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || pub == nil || len(pub.Snapshot.Readings) != 1 {
		t.Fatalf("expected recovery after stuck native call exited, got pub=%+v err=%v", pub, err)
	}
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("/healthz returned %d after recovery, want 200", recOK.Code)
	}
}

// TestServeSelfExitsOnPermanentNativeStallWithoutConcurrentClose verifies P1 R03:
// when a native collector blocks permanently (never unblocked until cleanup), Serve automatically
// returns ErrNativeStall after deadline + stallGrace so LaunchAgent KeepAlive restarts the process,
// WITHOUT calling Closer.Close() concurrently or re-entering the stuck collector.
func TestServeSelfExitsOnPermanentNativeStallWithoutConcurrentClose(t *testing.T) {
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })

	col := &closableCollector{
		name:      "smc",
		started:   make(chan struct{}),
		unblock:   unblock,
		ignoreCtx: true,
	}
	eng := NewEngine([]model.Collector{col}, 0, nil)
	eng.SetAcquireTimeout(25 * time.Millisecond)
	eng.SetStallGrace(50 * time.Millisecond)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr := ln.Addr().String()

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- serveWithListener(context.Background(), ln, eng, ServerConfig{
			MetricsPath:  "/metrics",
			MetricsMode:  MetricsModeV2,
			CloseTimeout: 30 * time.Millisecond,
		})
	}()

	// Trigger scrape that stalls permanently inside col.Collect.
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("stalled /metrics returned %d, want 500", resp.StatusCode)
	}

	// /healthz returns 503 STALLED while wedged.
	hResp, err := client.Get("http://" + addr + "/healthz")
	if err == nil {
		_ = hResp.Body.Close()
		if hResp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("stalled /healthz returned %d, want 503", hResp.StatusCode)
		}
	}

	// WITHOUT ever unblocking col, Serve MUST exit with ErrNativeStall for LaunchAgent KeepAlive restart!
	select {
	case sErr := <-serveErrCh:
		if !errors.Is(sErr, ErrNativeStall) {
			t.Fatalf("R03 violation: Serve returned %v, want ErrNativeStall", sErr)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("R03 violation: Serve stayed hung indefinitely on permanent native stall")
	}

	// Verify zero concurrent Close() and zero re-entry while the stuck native call is still blocked.
	if col.closedCount.Load() != 0 || col.closeWhile.Load() {
		t.Fatalf("R03 violation: Close() raced blocked native call: closed=%d closeWhile=%v",
			col.closedCount.Load(), col.closeWhile.Load())
	}
	if col.inFlight.Load() != 1 {
		t.Fatalf("expected exactly 1 wedged native call (no overlap/re-entry), got %d", col.inFlight.Load())
	}
}

// TestExpiredFlightUnderLockContentionNeverPublishesToCache verifies P2 R03b:
//  1. lock contention before flight creation anchors a single shared deadline inside the lock
//     (caller and worker never desync);
//  2. a flight that completes past f.deadline NEVER publishes or caches its stale generation.
func TestExpiredFlightUnderLockContentionNeverPublishesToCache(t *testing.T) {
	// 1. Lock contention: fast collector succeeds cleanly because deadline is set inside lock.
	fastCol := &fakeCollector{
		name: "smc",
		fn: func(_ context.Context, snap *model.Snapshot) (uint64, error) {
			snap.Readings = append(snap.Readings, model.Reading{
				Category: model.CategoryTemperature, Source: "smc", Group: "cpu",
				Sensor: "cpu_tp_tp01", Key: "Tp01", Value: 50.0, Unit: model.UnitCelsius,
			})
			return 0, nil
		},
	}
	engSync := NewEngine([]model.Collector{fastCol}, time.Minute, nil)
	engSync.SetAcquireTimeout(25 * time.Millisecond)
	defer engSync.Close()

	engSync.mu.Lock()
	syncErrCh := make(chan error, 1)
	go func() {
		_, err := engSync.CollectSnapshot(context.Background())
		syncErrCh <- err
	}()
	time.Sleep(45 * time.Millisecond)
	engSync.mu.Unlock()
	if err := <-syncErrCh; err != nil {
		t.Fatalf("R03b violation: lock contention desynced caller vs worker deadline: %v", err)
	}

	// 2. Slow collector ignoring ctx.Done and finishing AFTER f.deadline:
	// caller gets DeadlineExceeded AND runFlight MUST NOT publish or populate cache!
	finished := make(chan struct{})
	slowCol := &fakeCollector{
		name: "smc",
		fn: func(_ context.Context, snap *model.Snapshot) (uint64, error) {
			defer close(finished)
			time.Sleep(50 * time.Millisecond)
			snap.Readings = append(snap.Readings, model.Reading{
				Category: model.CategoryTemperature, Source: "smc", Group: "cpu",
				Sensor: "cpu_tp_tp01", Key: "Tp01", Value: 50.0, Unit: model.UnitCelsius,
			})
			return 0, nil
		},
	}
	engSlow := NewEngine([]model.Collector{slowCol}, time.Minute, nil)
	engSlow.SetAcquireTimeout(20 * time.Millisecond)
	defer engSlow.Close()

	if _, err := engSlow.CollectSnapshot(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("R03b violation: expected DeadlineExceeded, got %v", err)
	}
	<-finished
	// Allow runFlight to release activeFlight after finishing its 50ms call.
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		engSlow.mu.Lock()
		active := engSlow.activeFlight
		engSlow.mu.Unlock()
		if active == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	engSlow.mu.Lock()
	cached := engSlow.cached
	gen := engSlow.generation
	engSlow.mu.Unlock()
	if cached != nil || gen != 0 {
		t.Fatalf("R03b violation: expired flight published into cache (gen=%d cached=%v)", gen, cached != nil)
	}
}

// TestLegacyBatteryTemperatureV1OverrideContract verifies P2 R04:
// exact v1.1.1 fixed-slot TB0T..TB9T + TB1T/TB2T override indexing across EVERY sparse subset
// plus TB3T..TB9T (never renumbering sparse keys).
func TestLegacyBatteryTemperatureV1OverrideContract(t *testing.T) {
	mk := func(k string, v float64) model.Reading {
		return model.Reading{
			Category: model.CategoryTemperature, Source: "smc", Group: "battery",
			Sensor: "battery_" + strings.ToLower(k), Key: k, Value: v, Unit: model.UnitCelsius,
		}
	}
	cases := []struct {
		name      string
		readings  []model.Reading
		wantLines []string
		forbid    []string
	}{
		{
			name:      "only_TB0T",
			readings:  []model.Reading{mk("TB0T", 34)},
			wantLines: []string{`sensor_battery_celsius{index="1"} 34`},
			forbid:    []string{"sensor_temperature_battery_celsius", `index="2"`, `index="3"`},
		},
		{
			name:      "only_TB1T",
			readings:  []model.Reading{mk("TB1T", 35)},
			wantLines: []string{`sensor_battery_celsius{index="1"} 35`, `sensor_battery_celsius{index="2"} 35`},
			forbid:    []string{"sensor_temperature_battery_celsius", `index="3"`},
		},
		{
			name:      "only_TB2T",
			readings:  []model.Reading{mk("TB2T", 36)},
			wantLines: []string{`sensor_battery_celsius{index="2"} 36`, `sensor_battery_celsius{index="3"} 36`},
			forbid:    []string{"sensor_temperature_battery_celsius", `index="1"`},
		},
		{
			name:      "TB0T_and_TB1T",
			readings:  []model.Reading{mk("TB0T", 34), mk("TB1T", 35)},
			wantLines: []string{`sensor_battery_celsius{index="1"} 35`, `sensor_battery_celsius{index="2"} 35`},
			forbid:    []string{"sensor_temperature_battery_celsius", `index="3"`},
		},
		{
			name:      "TB0T_and_TB2T_sparse",
			readings:  []model.Reading{mk("TB0T", 34), mk("TB2T", 36)},
			wantLines: []string{`sensor_battery_celsius{index="1"} 34`, `sensor_battery_celsius{index="2"} 36`, `sensor_battery_celsius{index="3"} 36`},
			forbid:    []string{"sensor_temperature_battery_celsius"},
		},
		{
			name:      "TB1T_and_TB2T_sparse",
			readings:  []model.Reading{mk("TB1T", 35), mk("TB2T", 36)},
			wantLines: []string{`sensor_battery_celsius{index="1"} 35`, `sensor_battery_celsius{index="2"} 36`, `sensor_battery_celsius{index="3"} 36`},
			forbid:    []string{"sensor_temperature_battery_celsius"},
		},
		{
			name:      "all_three_TB0T_TB1T_TB2T",
			readings:  []model.Reading{mk("TB0T", 34), mk("TB1T", 35), mk("TB2T", 36)},
			wantLines: []string{`sensor_battery_celsius{index="1"} 35`, `sensor_battery_celsius{index="2"} 36`, `sensor_battery_celsius{index="3"} 36`},
			forbid:    []string{"sensor_temperature_battery_celsius"},
		},
		{
			name:      "TB3T_and_TB9T_fixed_slots_4_and_10",
			readings:  []model.Reading{mk("TB3T", 37), mk("TB9T", 38)},
			wantLines: []string{`sensor_battery_celsius{index="4"} 37`, `sensor_battery_celsius{index="10"} 38`},
			forbid:    []string{"sensor_battery_tbt_celsius", `index="1"`, `index="2"`, `index="3"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := &fakeCollector{
				name: "smc",
				fn: func(_ context.Context, snap *model.Snapshot) (uint64, error) {
					snap.Readings = append(snap.Readings, tc.readings...)
					return 0, nil
				},
			}
			eng := NewEngine([]model.Collector{fc}, 0, nil)
			defer eng.Close()
			h, _, err := NewHTTPHandler(eng, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeLegacy})
			if err != nil {
				t.Fatalf("NewHTTPHandler: %v", err)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /metrics returned %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			for _, w := range tc.wantLines {
				if !strings.Contains(body, w) {
					t.Errorf("R04 violation: missing %q in legacy output:\n%s", w, body)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(body, f) {
					t.Errorf("R04 violation: forbidden %q present in legacy output:\n%s", f, body)
				}
			}
		})
	}
}

// TestV2IOReport64BitIDNoMixAndResetOverflowTruncated verifies P2 R15 and P3 R13b/R14 at HTTP layer.
func TestV2IOReport64BitIDNoMixAndResetOverflowTruncated(t *testing.T) {
	fc := &fakeCollector{
		name: "ioreport",
		fn: func(_ context.Context, snap *model.Snapshot) (uint64, error) {
			snap.IOReport = model.IOReportData{
				Available:         true,
				ResetOverflow:     true,
				OverflowCount:     0,
				OverflowSaturated: false,
				Energy: []model.IOReportEnergyChannel{
					// Distinct 64-bit IDs sharing low 32 bits (eb37204c): MUST NOT collide or mix!
					{Subsystem: "gpu", Channel: "gpu_energy", ChannelID: "651b7cdeeb37204c", EnergyJoules: 90227, HasPower: false, Active: true},
					{Subsystem: "gpu", Channel: "gpu_energy", ChannelID: "87b6c819eb37204c", EnergyJoules: 154693, PowerWatts: 2, HasPower: true, Active: true},
					// Synthetic duplicate channel_id: second entry must NOT attach its power to first entry!
					{Subsystem: "cpu", Channel: "cpu_energy", ChannelID: "1111111111111111", EnergyJoules: 100, HasPower: false, Active: true},
					{Subsystem: "cpu", Channel: "cpu_energy", ChannelID: "1111111111111111", EnergyJoules: 200, PowerWatts: 99, HasPower: true, Active: true},
				},
			}
			return 0, nil
		},
	}
	eng := NewEngine([]model.Collector{fc}, 0, nil)
	defer eng.Close()
	h, _, err := NewHTTPHandler(eng, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeV2})
	if err != nil {
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics returned %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`macos_ioreport_energy_joules_total{channel="gpu_energy",channel_id="651b7cdeeb37204c",subsystem="gpu"} 90227`,
		`macos_ioreport_energy_joules_total{channel="gpu_energy",channel_id="87b6c819eb37204c",subsystem="gpu"} 154693`,
		`macos_ioreport_power_watts{channel="gpu_energy",channel_id="87b6c819eb37204c",subsystem="gpu"} 2`,
		`macos_sensor_exporter_collector_truncated{collector="ioreport"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("R15/R13b violation: missing %q in v2 output:\n%s", want, body)
		}
	}
	if strings.Contains(body, `macos_ioreport_power_watts{channel="gpu_energy",channel_id="651b7cdeeb37204c"`) {
		t.Errorf("R15 violation: power leaked onto channel 651b7cdeeb37204c:\n%s", body)
	}
	if strings.Contains(body, `macos_ioreport_power_watts{channel="cpu_energy",channel_id="1111111111111111"`) {
		t.Errorf("R15 violation: duplicate entry leaked power (99W) onto first cpu_energy entry:\n%s", body)
	}

	// R12 HTTP diagnostic proof: failed IOReport returning OverflowCount=1 with Available=false
	// MUST report collector_success=0, collector_truncated=1, AND preserve overflow diagnostic = 1!
	fcOvfFail := &fakeCollector{
		name: "ioreport",
		fn: func(_ context.Context, snap *model.Snapshot) (uint64, error) {
			snap.IOReport = model.IOReportData{
				Available:     false,
				OverflowCount: 1,
			}
			return 0, errors.New("no usable observations")
		},
	}
	engOvf := NewEngine([]model.Collector{fcOvfFail}, 0, nil)
	defer engOvf.Close()
	hOvf, _, err := NewHTTPHandler(engOvf, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeV2})
	if err != nil {
		t.Fatalf("NewHTTPHandler overflow fail: %v", err)
	}
	recOvf := httptest.NewRecorder()
	hOvf.ServeHTTP(recOvf, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recOvf.Code != http.StatusOK {
		t.Fatalf("v2 /metrics expected 200 with collector health gauges, got %d", recOvf.Code)
	}
	bodyOvf := recOvf.Body.String()
	for _, want := range []string{
		`macos_sensor_exporter_collector_success{collector="ioreport"} 0`,
		`macos_sensor_exporter_collector_truncated{collector="ioreport"} 1`,
		`macos_ioreport_energy_overflow_channels 1`,
	} {
		if !strings.Contains(bodyOvf, want) {
			t.Errorf("R12 violation: missing %q on overflow-only failed IOReport scrape:\n%s", want, bodyOvf)
		}
	}
}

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

	resCh2 := make(chan *PublishedSnapshot, 1)
	errCh2 := make(chan error, 1)
	go func() {
		pub, err := eng.CollectSnapshot(context.Background())
		resCh2 <- pub
		errCh2 <- err
	}()

	time.Sleep(25 * time.Millisecond)
	cancel1()

	if err := <-errCh1; err == nil {
		t.Fatalf("expected Caller 1 to observe context cancellation")
	}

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
	closeDelay  time.Duration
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
	if c.closeDelay > 0 {
		time.Sleep(c.closeDelay)
	}
	c.closedCount.Add(1)
}

// TestBoundedShutdownDrainsAndBoundsBlockingCloseOnce verifies #4 and R06.
func TestBoundedShutdownDrainsAndBoundsBlockingCloseOnce(t *testing.T) {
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
			t.Fatalf("CloseWithTimeout should drain cleanly: %v", err)
		}
		if err := <-done; err == nil {
			t.Fatalf("canceled acquisition should return error")
		}
		if col.closeWhile.Load() || col.closedCount.Load() != 1 {
			t.Fatalf("Close() must run once strictly after drain: count=%d while=%v", col.closedCount.Load(), col.closeWhile.Load())
		}
	})

	t.Run("concurrent_close_bounds_blocking_closer_and_runs_once", func(t *testing.T) {
		col := &closableCollector{name: "ioreport", started: make(chan struct{}), unblock: make(chan struct{}), closeDelay: 120 * time.Millisecond}
		eng := NewEngine([]model.Collector{col}, 0, nil)

		start := time.Now()
		var wg sync.WaitGroup
		errs := make(chan error, 3)
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- eng.CloseWithTimeout(25 * time.Millisecond)
			}()
		}
		wg.Wait()
		elapsed := time.Since(start)
		close(errs)

		if elapsed > 100*time.Millisecond {
			t.Fatalf("R06 violation: blocking Close() exceeded 25ms timeout (elapsed=%s)", elapsed)
		}
		for err := range errs {
			if err == nil {
				t.Errorf("R06 violation: expected timeout error for 120ms closer with 25ms bound")
			}
		}

		// Wait for the single background closer to complete and verify it ran EXACTLY once.
		if err := eng.CloseWithTimeout(time.Second); err != nil {
			t.Fatalf("retry CloseWithTimeout after completion should return nil, got %v", err)
		}
		if got := col.closedCount.Load(); got != 1 {
			t.Fatalf("R06 violation: Closer.Close() called %d times, want 1", got)
		}
	})
}

// TestValidateMetricsPathStrictRoutingAndHTTP500OnError verifies R07 and R08.
func TestValidateMetricsPathStrictRoutingAndHTTP500OnError(t *testing.T) {
	badPaths := []string{
		"", "metrics", "/", "/healthz", "/metrics?a=1", "/metrics#x",
		"/a//b", "/metrics/../x", "/metrics foo",
		"/metrics/{", "/{name}", "/%68ealthz", "/metrics/",
	}
	for _, bad := range badPaths {
		if err := ValidateMetricsPath(bad); err == nil {
			t.Errorf("ValidateMetricsPath(%q) expected error, got nil", bad)
		}
		eng := NewEngine([]model.Collector{&fakeCollector{name: "fake"}}, 0, nil)
		if _, _, err := NewHTTPHandler(eng, ServerConfig{MetricsPath: bad, MetricsMode: MetricsModeV2}); err == nil {
			t.Errorf("NewHTTPHandler(%q) expected error without panic, got nil", bad)
		}
		eng.Close()
	}
	for _, good := range []string{"/metrics", "/custom/metrics", "/v2/prom_1.0"} {
		if err := ValidateMetricsPath(good); err != nil {
			t.Errorf("ValidateMetricsPath(%q) unexpected error: %v", good, err)
		}
	}

	// R07: Failed hardware acquisition with IncludeGoStats=true MUST return HTTP 500, NOT HTTP 200!
	eng := NewEngine([]model.Collector{&fakeCollector{name: "fake"}}, 0, nil)
	h, _, err := NewHTTPHandler(eng, ServerConfig{
		MetricsPath:    "/metrics",
		MetricsMode:    MetricsModeV2,
		IncludeGoStats: true,
		Build:          BuildInfo{Version: "2.0.0-test"},
	})
	if err != nil {
		t.Fatalf("NewHTTPHandler failed: %v", err)
	}

	// Unknown mistyped path returns 404.
	rec404 := httptest.NewRecorder()
	h.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/metricz", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("GET /metricz returned %d, want 404", rec404.Code)
	}

	// Exact root returns 200 HTML.
	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "/metrics") {
		t.Fatalf("GET / returned %d body=%q", recRoot.Code, recRoot.Body.String())
	}

	// Shut down engine -> /metrics MUST return HTTP 500 even with Go stats enabled (R07).
	eng.Close()
	rec500 := httptest.NewRecorder()
	h.ServeHTTP(rec500, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec500.Code != http.StatusInternalServerError {
		t.Fatalf("R07 violation: failed hardware acquisition with GoStats returned HTTP %d, want 500", rec500.Code)
	}

	// R07: Legacy gather MUST return HTTP 500 when hardware collector fails and 0 legacy metrics
	// are emitted, EVEN when default `self` collector succeeds and with/without Go stats!
	for _, goStats := range []bool{false, true} {
		failingCol := &fakeCollector{
			name: "smc",
			fn: func(_ context.Context, _ *model.Snapshot) (uint64, error) {
				return 0, errors.New("smc read failed")
			},
		}
		engFail := NewEngine([]model.Collector{failingCol, selfobs.NewCollector()}, 0, nil)
		hFail, _, err := NewHTTPHandler(engFail, ServerConfig{
			MetricsPath:    "/metrics",
			MetricsMode:    MetricsModeLegacy,
			IncludeGoStats: goStats,
		})
		if err != nil {
			t.Fatalf("NewHTTPHandler legacy failed: %v", err)
		}
		recFail := httptest.NewRecorder()
		hFail.ServeHTTP(recFail, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		engFail.Close()
		if recFail.Code != http.StatusInternalServerError {
			t.Fatalf("R07 violation: failed SMC + succeeding self in legacy mode (goStats=%v) returned HTTP %d, want 500", goStats, recFail.Code)
		}
	}

	// R07 partial result preservation: if SMC emits readings while HID fails, legacy still serves HTTP 200 with SMC metrics.
	okSMC := &fakeCollector{
		name: "smc",
		fn: func(_ context.Context, snap *model.Snapshot) (uint64, error) {
			snap.Readings = append(snap.Readings, model.Reading{
				Category: model.CategoryTemperature, Source: "smc", Group: "ambient",
				Sensor: "airflow_left", Key: "TaLP", Value: 30.0, Unit: model.UnitCelsius, LegacyID: "Airflow Left",
			})
			return 0, nil
		},
	}
	failHID := &fakeCollector{
		name: "hid",
		fn:   func(_ context.Context, _ *model.Snapshot) (uint64, error) { return 0, errors.New("hid failed") },
	}
	engPartial := NewEngine([]model.Collector{okSMC, failHID, selfobs.NewCollector()}, 0, nil)
	hPartial, _, err := NewHTTPHandler(engPartial, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeLegacy})
	if err != nil {
		t.Fatalf("NewHTTPHandler partial legacy failed: %v", err)
	}
	recPartial := httptest.NewRecorder()
	hPartial.ServeHTTP(recPartial, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	engPartial.Close()
	if recPartial.Code != http.StatusOK || !strings.Contains(recPartial.Body.String(), "sensor_temperature_airflow_left_celsius 30") {
		t.Fatalf("R07 partial legacy output lost: code=%d body=%s", recPartial.Code, recPartial.Body.String())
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
			eng := NewEngine(cols, 0, nil)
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
	isAS := platform.Family(hw.Family).IsAppleSilicon()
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
			// Pin to one OS thread so Go M-migration across cores does not confound native
			// leak measurement with one-time per-thread macOS MIG/XPC Mach reply ports (R17a).
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()

			if cl, ok := c.(Closer); ok {
				defer cl.Close()
			}
			// Bounded warmup + explicit GC cycle so Go runtime / -race GC mark-worker OS threads
			// allocate their one-time Mach thread ports before steady-state leak windows begin (R17a).
			for range 10 {
				s := model.Snapshot{Hardware: hw}
				if _, err := c.Collect(context.Background(), &s); err != nil {
					if c.Name() == "ioreport" && !isAS {
						t.Skipf("ioreport unsupported on %s: %v", hw.Family, err)
					}
					t.Fatalf("collector %q warmup failed: %v", c.Name(), err)
				}
			}
			runtime.GC()
			const windowIters = 10
			before := readPorts()
			var lastSnap model.Snapshot
			for range windowIters {
				s := model.Snapshot{Hardware: hw}
				if _, err := c.Collect(context.Background(), &s); err != nil {
					t.Fatalf("collector %q failed during window 1 leak check: %v", c.Name(), err)
				}
				lastSnap = s
			}
			mid := readPorts()
			for range windowIters {
				s := model.Snapshot{Hardware: hw}
				if _, err := c.Collect(context.Background(), &s); err != nil {
					t.Fatalf("collector %q failed during window 2 leak check: %v", c.Name(), err)
				}
				lastSnap = s
			}
			after := readPorts()
			w1Delta := int64(mid) - int64(before)
			w2Delta := int64(after) - int64(mid)
			totalDelta := int64(after) - int64(before)
			t.Logf("collector=%s family=%s ports=%d->%d->%d w1=%+d w2=%+d total=%+d over %d scrapes",
				c.Name(), hw.Family, before, mid, after, w1Delta, w2Delta, totalDelta, 2*windowIters)

			// Verify expected host telemetry actually produced data (R17).
			switch c.Name() {
			case "smc":
				if len(lastSnap.Readings) == 0 {
					t.Errorf("smc produced 0 readings")
				}
			case "hid":
				if isAS && len(lastSnap.Readings) == 0 {
					t.Errorf("hid produced 0 readings on Apple Silicon")
				}
			case "thermal":
				if !lastSnap.Thermal.Available {
					t.Errorf("thermal unavailable")
				}
			case "gpu":
				if len(lastSnap.GPUs) == 0 {
					t.Errorf("gpu produced 0 devices")
				}
			case "storage":
				if len(lastSnap.Storage) == 0 {
					t.Errorf("storage produced 0 devices")
				}
			}
			// Fail on sustained growth across consecutive windows, excessive total growth,
			// or exceeding the absolute Mach port ceiling.
			if w2Delta > 2 || (w1Delta > 2 && w2Delta > 0) || totalDelta > 4 || after > 128 {
				t.Errorf("collector %q leaked Mach ports: ports=%d->%d->%d w1=%+d w2=%+d total=%+d",
					c.Name(), before, mid, after, w1Delta, w2Delta, totalDelta)
			}
		})
	}
}

// TestRepeatedMultiScrapeInProcess exercises repeated full-engine collection inside a single
// process for leaks(1) --atExit verification in scripts/verify_soak.sh (R17).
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

	hw := platform.Detect()
	isAS := platform.Family(hw.Family).IsAppleSilicon()

	for i := range 15 {
		pub, err := eng.CollectSnapshot(context.Background())
		if err != nil {
			t.Fatalf("iteration %d failed: %v", i, err)
		}
		if pub.Snapshot == nil || len(pub.Snapshot.Readings) == 0 {
			t.Fatalf("iteration %d yielded empty readings", i)
		}
		for _, st := range pub.Snapshot.Collectors {
			if st.Name == "ioreport" && !isAS {
				continue
			}
			if !st.Success {
				t.Fatalf("iteration %d collector %q failed: %s", i, st.Name, st.Error)
			}
		}
		smcReadings, hidReadings := 0, 0
		for _, r := range pub.Snapshot.Readings {
			if r.Source == "smc" {
				smcReadings++
			}
			if r.Source == "hid" {
				hidReadings++
			}
		}
		if smcReadings == 0 {
			t.Fatalf("iteration %d produced 0 SMC readings", i)
		}
		if isAS && hidReadings == 0 {
			t.Fatalf("iteration %d produced 0 HID readings on Apple Silicon", i)
		}
		if isAS && (!pub.Snapshot.IOReport.Available || len(pub.Snapshot.IOReport.Energy) == 0) {
			t.Fatalf("iteration %d produced no live IOReport energy observations on Apple Silicon", i)
		}
	}
}

type mockSMCKey struct {
	key        string
	indexFail  bool
	infoKROK   bool
	infoSMCRes uint8
	dataType   string
	dataSize   uint32
	raw        []byte
}

type mockSMCDevice struct {
	mu   sync.Mutex
	keys []mockSMCKey
}

func (m *mockSMCDevice) setKeys(keys []mockSMCKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append([]mockSMCKey(nil), keys...)
}

func (m *mockSMCDevice) Open() (uint32, uint32) { return 1, 0 }
func (m *mockSMCDevice) Close(uint32)           {}

func (m *mockSMCDevice) ReadKeyCount(uint32) (uint32, uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return uint32(len(m.keys)), 0
}

func (m *mockSMCDevice) ReadKeyAtIndex(_ uint32, idx uint32) (string, bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if int(idx) >= len(m.keys) {
		return "", true, false
	}
	k := m.keys[idx]
	if k.indexFail {
		return "", false, false
	}
	return k.key, false, true
}

func (m *mockSMCDevice) ReadKeyInfo(_ uint32, key string) (string, uint32, uint8, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.keys {
		if k.key == key {
			return k.dataType, k.dataSize, k.infoSMCRes, k.infoKROK
		}
	}
	return "", 0, 0x84, true
}

func (m *mockSMCDevice) ReadBytes(_ uint32, key string, dataSize uint32) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.keys {
		if k.key == key {
			if uint32(len(k.raw)) < dataSize {
				return nil, false
			}
			out := make([]byte, dataSize)
			copy(out, k.raw[:dataSize])
			return out, true
		}
	}
	return nil, false
}

// TestSMCSplitBatchFanRecoveryAndNonScalarQuarantineHTTP verifies end-to-end from readMeta
// through Engine and HTTP Prometheus exposition for R02g (split-batch fan sub-key type update
// preserved across FNum quarantine) and R02h (same-width non-scalar transitions quarantined
// while transient transport errors preserve last-good inventory).
func TestSMCSplitBatchFanRecoveryAndNonScalarQuarantineHTTP(t *testing.T) {
	scrapeHTTP := func(t *testing.T, h http.Handler) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	t.Run("R02g_split_batch_and_simultaneous_fan_recovery", func(t *testing.T) {
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		dev := &mockSMCDevice{}
		col := smc.NewCollectorWithDevice(false, dev, func() time.Time { return now })
		eng := NewEngine([]model.Collector{col}, 0, nil)
		defer eng.Close()
		h, _, err := NewHTTPHandler(eng, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeV2})
		if err != nil {
			t.Fatalf("NewHTTPHandler failed: %v", err)
		}

		// 1. Initial discovery: FNum=1 (ui8/1), F0Ac=fpe2/2 (0x10 0x00 => 1024 RPM).
		dev.setKeys([]mockSMCKey{
			{key: "FNum", infoKROK: true, dataType: "ui8", dataSize: 1, raw: []byte{0x01}},
			{key: "F0Ac", infoKROK: true, dataType: "fpe2", dataSize: 2, raw: []byte{0x10, 0x00}},
		})
		body := scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_fan_rpm{fan="1",kind="current"} 1024`) {
			t.Fatalf("step 1 expected success=1 and 1024 RPM, got:\n%s", body)
		}

		// 2. Refresh after backoff: FNum switches to si8/1 (0xFF), F0Ac verified as ui16/2 (0x10 0x00).
		now = now.Add(20 * time.Second)
		dev.setKeys([]mockSMCKey{
			{key: "FNum", infoKROK: true, dataType: "si8", dataSize: 1, raw: []byte{0xFF}},
			{key: "F0Ac", infoKROK: true, dataType: "ui16", dataSize: 2, raw: []byte{0x10, 0x00}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 0`) ||
			strings.Contains(body, `macos_sensor_fans`) ||
			strings.Contains(body, `macos_sensor_fan_rpm`) {
			t.Fatalf("step 2 expected success=0 and no fan metrics, got:\n%s", body)
		}

		// 3. Backoff scrape (before next retry): still success=0, no fan metrics.
		now = now.Add(5 * time.Second)
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 0`) ||
			strings.Contains(body, `macos_sensor_fans`) ||
			strings.Contains(body, `macos_sensor_fan_rpm`) {
			t.Fatalf("step 3 backoff expected success=0 and no fan metrics, got:\n%s", body)
		}

		// 4. Split-batch recovery after backoff: FNum returns ui8/1, F0Ac index transiently fails.
		// MUST report 4096 RPM (using verified ui16/2), NEVER stale 1024 RPM!
		now = now.Add(60 * time.Second)
		dev.setKeys([]mockSMCKey{
			{key: "FNum", infoKROK: true, dataType: "ui8", dataSize: 1, raw: []byte{0x01}},
			{key: "F0Ac", indexFail: true, infoKROK: true, dataType: "ui16", dataSize: 2, raw: []byte{0x10, 0x00}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_fans 1`) ||
			!strings.Contains(body, `macos_sensor_fan_rpm{fan="1",kind="current"} 4096`) {
			t.Fatalf("R02g violation: split-batch recovery expected success=1 and 4096 RPM, got:\n%s", body)
		}

		// 5. Simultaneous recovery control: both FNum and F0Ac discovered -> identical 4096 RPM.
		now = now.Add(2 * time.Minute)
		dev.setKeys([]mockSMCKey{
			{key: "FNum", infoKROK: true, dataType: "ui8", dataSize: 1, raw: []byte{0x01}},
			{key: "F0Ac", infoKROK: true, dataType: "ui16", dataSize: 2, raw: []byte{0x10, 0x00}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_fan_rpm{fan="1",kind="current"} 4096`) {
			t.Fatalf("simultaneous recovery control expected 4096 RPM, got:\n%s", body)
		}
	})

	t.Run("R02h_non_scalar_fnum_ch8_1_quarantined", func(t *testing.T) {
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		dev := &mockSMCDevice{}
		col := smc.NewCollectorWithDevice(false, dev, func() time.Time { return now })
		eng := NewEngine([]model.Collector{col}, 0, nil)
		defer eng.Close()
		h, _, err := NewHTTPHandler(eng, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeV2})
		if err != nil {
			t.Fatalf("NewHTTPHandler failed: %v", err)
		}

		// 1. Initial FNum ui8/1 = 1.
		dev.setKeys([]mockSMCKey{
			{key: "FNum", infoKROK: true, dataType: "ui8", dataSize: 1, raw: []byte{0x01}},
		})
		body := scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_fans 1`) {
			t.Fatalf("initial FNum scrape failed:\n%s", body)
		}

		// 2. FNum switches to same-width non-scalar ch8*/1 with 0xFF -> MUST quarantine (NO 255 fans!).
		now = now.Add(20 * time.Second)
		dev.setKeys([]mockSMCKey{
			{key: "FNum", infoKROK: true, dataType: "ch8*", dataSize: 1, raw: []byte{0xFF}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 0`) ||
			strings.Contains(body, `macos_sensor_fans`) {
			t.Fatalf("R02h violation: non-scalar ch8*/1 FNum published fan_count:\n%s", body)
		}

		// 3. Backoff scrape: still quarantined, NO 255 fans!
		now = now.Add(5 * time.Second)
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 0`) ||
			strings.Contains(body, `macos_sensor_fans`) {
			t.Fatalf("R02h violation: backoff non-scalar FNum published fan_count:\n%s", body)
		}

		// 4. Recovery back to ui8/1 = 1.
		now = now.Add(60 * time.Second)
		dev.setKeys([]mockSMCKey{
			{key: "FNum", infoKROK: true, dataType: "ui8", dataSize: 1, raw: []byte{0x01}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_fans 1`) {
			t.Fatalf("R02h recovery for FNum failed:\n%s", body)
		}
	})

	t.Run("R02h_non_scalar_sole_tb1t_ch8_2_and_transport_error_control", func(t *testing.T) {
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		dev := &mockSMCDevice{}
		col := smc.NewCollectorWithDevice(false, dev, func() time.Time { return now })
		eng := NewEngine([]model.Collector{col}, 0, nil)
		defer eng.Close()
		h, _, err := NewHTTPHandler(eng, ServerConfig{MetricsPath: "/metrics", MetricsMode: MetricsModeV2})
		if err != nil {
			t.Fatalf("NewHTTPHandler failed: %v", err)
		}

		// 1. Initial sole TB1T sp78/2 = 34 °C (0x22 0x00).
		dev.setKeys([]mockSMCKey{
			{key: "TB1T", infoKROK: true, dataType: "sp78", dataSize: 2, raw: []byte{0x22, 0x00}},
		})
		body := scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_temperature_celsius{group="battery",key="TB1T",sensor="battery_tb1t",source="smc"} 34`) {
			t.Fatalf("initial TB1T scrape expected 34 C, got:\n%s", body)
		}

		// 2. Periodic refresh hits transient SMC busy status (0x85) -> transport error MUST keep
		// cached TB1T usable (34 C) and schedule short 15s retry (not 30m).
		now = now.Add(31 * time.Minute)
		dev.setKeys([]mockSMCKey{
			{key: "TB1T", infoKROK: true, infoSMCRes: 0x85, dataType: "", dataSize: 0, raw: []byte{0x22, 0x00}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_temperature_celsius{group="battery",key="TB1T",sensor="battery_tb1t",source="smc"} 34`) {
			t.Fatalf("R02h transport-error control should preserve cached TB1T 34 C, got:\n%s", body)
		}

		// 3. Short retry after 20s sees TB1T switch to same-width non-scalar ch8*/2 (0x2B 0x00 = 43 if misdecoded)
		// -> MUST quarantine immediately, NO 43 C!
		now = now.Add(20 * time.Second)
		dev.setKeys([]mockSMCKey{
			{key: "TB1T", infoKROK: true, dataType: "ch8*", dataSize: 2, raw: []byte{0x2B, 0x00}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 0`) ||
			strings.Contains(body, `macos_sensor_temperature_celsius`) {
			t.Fatalf("R02h violation: non-scalar ch8*/2 TB1T published temperature:\n%s", body)
		}

		// 4. Backoff scrape (5s later): still quarantined, NO 43 C!
		now = now.Add(5 * time.Second)
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 0`) ||
			strings.Contains(body, `macos_sensor_temperature_celsius`) {
			t.Fatalf("R02h violation: backoff non-scalar TB1T published temperature:\n%s", body)
		}

		// 5. Recovery after backoff: TB1T returns sp78/2 = 34 °C.
		now = now.Add(60 * time.Second)
		dev.setKeys([]mockSMCKey{
			{key: "TB1T", infoKROK: true, dataType: "sp78", dataSize: 2, raw: []byte{0x22, 0x00}},
		})
		body = scrapeHTTP(t, h)
		if !strings.Contains(body, `macos_sensor_exporter_collector_success{collector="smc"} 1`) ||
			!strings.Contains(body, `macos_sensor_temperature_celsius{group="battery",key="TB1T",sensor="battery_tb1t",source="smc"} 34`) {
			t.Fatalf("R02h recovery for TB1T expected 34 C, got:\n%s", body)
		}
	})
}
