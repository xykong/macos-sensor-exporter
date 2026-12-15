package exporter

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// MetricsMode selects which Prometheus metric schema(s) to expose.
type MetricsMode string

const (
	MetricsModeV2     MetricsMode = "v2"
	MetricsModeLegacy MetricsMode = "legacy"
	MetricsModeBoth   MetricsMode = "both"
)

// PrometheusCollector implements prometheus.Collector with static Descs (no DescribeByCollect),
// strict deduplication (preventing /metrics HTTP 500 collisions), and 0-warning promlint compliance.
type PrometheusCollector struct {
	engine *Engine
	mode   MetricsMode
	build  BuildInfo

	// Static v2 descriptors
	descBuildInfo         *prometheus.Desc
	descHardwareInfo      *prometheus.Desc
	descPerfLevelCores    *prometheus.Desc
	descTempCelsius       *prometheus.Desc
	descPowerWatts        *prometheus.Desc
	descVoltageVolts      *prometheus.Desc
	descCurrentAmperes    *prometheus.Desc
	descFanCount          *prometheus.Desc
	descFanRPM            *prometheus.Desc
	descFanMode           *prometheus.Desc
	descFanForceTest      *prometheus.Desc
	descThermalLevel      *prometheus.Desc
	descThermalInfo       *prometheus.Desc
	descGPUUtilRatio      *prometheus.Desc
	descGPUMemBytes       *prometheus.Desc
	descGPURecoveries     *prometheus.Desc
	descBatteryHealth     *prometheus.Desc
	descBatteryCharge     *prometheus.Desc
	descBatteryCycles     *prometheus.Desc
	descBatteryMaxCycles  *prometheus.Desc
	descBatteryTemp       *prometheus.Desc
	descBatteryPower      *prometheus.Desc
	descBatteryExternal   *prometheus.Desc
	descBatteryCharging   *prometheus.Desc
	descAdapterWatts      *prometheus.Desc
	descAdapterVolts      *prometheus.Desc
	descAdapterAmperes    *prometheus.Desc
	descStorageBytes      *prometheus.Desc
	descStorageOps        *prometheus.Desc
	descStorageErrors     *prometheus.Desc
	descStorageRetries    *prometheus.Desc
	descNVMeTemp          *prometheus.Desc
	descNVMeSpare         *prometheus.Desc
	descNVMeSpareThresh   *prometheus.Desc
	descNVMeUsed          *prometheus.Desc
	descNVMeCritWarn      *prometheus.Desc
	descNVMeMediaErrors   *prometheus.Desc
	descNVMeDataBytes     *prometheus.Desc
	descNVMePowerOnSec    *prometheus.Desc
	descNVMeUnsafeSD      *prometheus.Desc
	descIOREnergyJoules   *prometheus.Desc
	descIORPowerWatts     *prometheus.Desc
	descIORUVWarnTotal    *prometheus.Desc
	descIORUVWarnActive   *prometheus.Desc
	descIORCLTMThrottled  *prometheus.Desc
	descGUISessionActive  *prometheus.Desc
	descGUIOnConsole      *prometheus.Desc
	descGUILoginDone      *prometheus.Desc
	descCollectorDuration *prometheus.Desc
	descCollectorSuccess  *prometheus.Desc
	descCollectorDropped  *prometheus.Desc
	descSelfMachPorts     *prometheus.Desc
	descSelfRSSBytes      *prometheus.Desc
}

// NewPrometheusCollector constructs a v2 Prometheus collector backed by Engine.
func NewPrometheusCollector(engine *Engine, mode MetricsMode, build BuildInfo) *PrometheusCollector {
	return &PrometheusCollector{
		engine: engine,
		mode:   mode,
		build:  build,

		descBuildInfo: prometheus.NewDesc(
			"macos_sensor_exporter_build_info",
			"Build metadata for macos-sensor-exporter.",
			[]string{"version", "commit", "date", "go_version"}, nil,
		),
		descHardwareInfo: prometheus.NewDesc(
			"macos_hardware_info",
			"Static macOS host hardware and OS identity.",
			[]string{"model", "chip", "family", "arch", "os_version", "os_build"}, nil,
		),
		descPerfLevelCores: prometheus.NewDesc(
			"macos_cpu_perflevel_cores",
			"Number of CPU cores per macOS sysctl performance level.",
			[]string{"level", "name", "kind"}, nil,
		),
		descTempCelsius: prometheus.NewDesc(
			"macos_sensor_temperature_celsius",
			"Hardware temperature sensor reading in degrees Celsius.",
			[]string{"source", "group", "sensor", "key"}, nil,
		),
		descPowerWatts: prometheus.NewDesc(
			"macos_sensor_power_watts",
			"Hardware power rail reading in watts.",
			[]string{"source", "group", "sensor", "key"}, nil,
		),
		descVoltageVolts: prometheus.NewDesc(
			"macos_sensor_voltage_volts",
			"Hardware voltage rail reading in volts.",
			[]string{"source", "group", "sensor", "key"}, nil,
		),
		descCurrentAmperes: prometheus.NewDesc(
			"macos_sensor_current_amperes",
			"Hardware current rail reading in amperes.",
			[]string{"source", "group", "sensor", "key"}, nil,
		),
		descFanCount: prometheus.NewDesc(
			"macos_sensor_fans",
			"Total number of detected cooling fans.",
			nil, nil,
		),
		descFanRPM: prometheus.NewDesc(
			"macos_sensor_fan_rpm",
			"Cooling fan speed in revolutions per minute.",
			[]string{"fan", "kind"}, nil,
		),
		descFanMode: prometheus.NewDesc(
			"macos_sensor_fan_mode_info",
			"Cooling fan control mode (auto or manual).",
			[]string{"fan", "mode"}, nil,
		),
		descFanForceTest: prometheus.NewDesc(
			"macos_sensor_fan_force_test",
			"Whether AppleSMC fan force-test override (Ftst) is active (1) or inactive (0).",
			nil, nil,
		),
		descThermalLevel: prometheus.NewDesc(
			"macos_thermal_pressure_level",
			"macOS system thermal pressure level (0=nominal, 1=moderate, 2=heavy, 3=trapping, 4=sleeping).",
			nil, nil,
		),
		descThermalInfo: prometheus.NewDesc(
			"macos_thermal_pressure_info",
			"Current macOS system thermal pressure level name.",
			[]string{"level_name"}, nil,
		),
		descGPUUtilRatio: prometheus.NewDesc(
			"macos_gpu_utilization_ratio",
			"GPU engine utilization ratio (0 to 1) reported by IOAccelerator.",
			[]string{"gpu", "model", "engine"}, nil,
		),
		descGPUMemBytes: prometheus.NewDesc(
			"macos_gpu_memory_bytes",
			"GPU system memory usage in bytes reported by IOAccelerator.",
			[]string{"gpu", "model", "state"}, nil,
		),
		descGPURecoveries: prometheus.NewDesc(
			"macos_gpu_recoveries_total",
			"Total GPU recovery (hang/reset) events reported by IOAccelerator.",
			[]string{"gpu", "model"}, nil,
		),
		descBatteryHealth: prometheus.NewDesc(
			"macos_battery_health_ratio",
			"Battery full-charge capacity divided by design capacity.",
			nil, nil,
		),
		descBatteryCharge: prometheus.NewDesc(
			"macos_battery_charge_ratio",
			"Current battery state of charge ratio (0 to 1).",
			nil, nil,
		),
		descBatteryCycles: prometheus.NewDesc(
			"macos_battery_cycles_total",
			"Total battery charge cycles completed.",
			nil, nil,
		),
		descBatteryMaxCycles: prometheus.NewDesc(
			"macos_battery_design_cycles",
			"Rated battery design cycle capacity.",
			nil, nil,
		),
		descBatteryTemp: prometheus.NewDesc(
			"macos_battery_temperature_celsius",
			"Battery pack temperature in degrees Celsius.",
			nil, nil,
		),
		descBatteryPower: prometheus.NewDesc(
			"macos_battery_power_watts",
			"Instantaneous battery power draw or charge magnitude in watts.",
			nil, nil,
		),
		descBatteryExternal: prometheus.NewDesc(
			"macos_battery_external_connected",
			"Whether external AC/USB-C power is connected (1) or not (0).",
			nil, nil,
		),
		descBatteryCharging: prometheus.NewDesc(
			"macos_battery_charging",
			"Whether the battery is actively charging (1) or not (0).",
			nil, nil,
		),
		descAdapterWatts: prometheus.NewDesc(
			"macos_power_adapter_watts",
			"Negotiated external power adapter rating in watts.",
			nil, nil,
		),
		descAdapterVolts: prometheus.NewDesc(
			"macos_power_adapter_volts",
			"Negotiated external power adapter voltage in volts.",
			nil, nil,
		),
		descAdapterAmperes: prometheus.NewDesc(
			"macos_power_adapter_amperes",
			"Negotiated external power adapter current in amperes.",
			nil, nil,
		),
		descStorageBytes: prometheus.NewDesc(
			"macos_storage_io_bytes_total",
			"Cumulative storage bytes transferred reported by IOBlockStorageDriver.",
			[]string{"device", "model", "direction"}, nil,
		),
		descStorageOps: prometheus.NewDesc(
			"macos_storage_io_operations_total",
			"Cumulative storage I/O operations reported by IOBlockStorageDriver.",
			[]string{"device", "model", "direction"}, nil,
		),
		descStorageErrors: prometheus.NewDesc(
			"macos_storage_io_errors_total",
			"Cumulative storage I/O errors reported by IOBlockStorageDriver.",
			[]string{"device", "model", "direction"}, nil,
		),
		descStorageRetries: prometheus.NewDesc(
			"macos_storage_io_retries_total",
			"Cumulative storage I/O retries reported by IOBlockStorageDriver.",
			[]string{"device", "model", "direction"}, nil,
		),
		descNVMeTemp: prometheus.NewDesc(
			"macos_nvme_smart_temperature_celsius",
			"NVMe composite controller temperature in degrees Celsius.",
			[]string{"device", "model"}, nil,
		),
		descNVMeSpare: prometheus.NewDesc(
			"macos_nvme_smart_available_spare_ratio",
			"NVMe remaining spare capacity ratio (0 to 1).",
			[]string{"device", "model"}, nil,
		),
		descNVMeSpareThresh: prometheus.NewDesc(
			"macos_nvme_smart_available_spare_threshold_ratio",
			"NVMe available spare warning threshold ratio (0 to 1).",
			[]string{"device", "model"}, nil,
		),
		descNVMeUsed: prometheus.NewDesc(
			"macos_nvme_smart_percentage_used_ratio",
			"NVMe vendor-estimated endurance used ratio (1.0 equals 100% rated wear).",
			[]string{"device", "model"}, nil,
		),
		descNVMeCritWarn: prometheus.NewDesc(
			"macos_nvme_smart_critical_warning",
			"NVMe SMART critical warning bitmask (0 means healthy).",
			[]string{"device", "model"}, nil,
		),
		descNVMeMediaErrors: prometheus.NewDesc(
			"macos_nvme_smart_media_errors_total",
			"Total NVMe media and data integrity errors.",
			[]string{"device", "model"}, nil,
		),
		descNVMeDataBytes: prometheus.NewDesc(
			"macos_nvme_smart_data_bytes_total",
			"Lifetime NVMe data bytes transferred from SMART counters.",
			[]string{"device", "model", "direction"}, nil,
		),
		descNVMePowerOnSec: prometheus.NewDesc(
			"macos_nvme_smart_power_on_seconds_total",
			"Cumulative NVMe power-on duration in seconds.",
			[]string{"device", "model"}, nil,
		),
		descNVMeUnsafeSD: prometheus.NewDesc(
			"macos_nvme_smart_unsafe_shutdowns_total",
			"Total NVMe unsafe shutdown events.",
			[]string{"device", "model"}, nil,
		),
		descIOREnergyJoules: prometheus.NewDesc(
			"macos_ioreport_energy_joules_total",
			"Cumulative energy reported by libIOReport Energy Model in joules (active non-frozen channels only).",
			[]string{"subsystem", "channel"}, nil,
		),
		descIORPowerWatts: prometheus.NewDesc(
			"macos_ioreport_power_watts",
			"Derived average power between consecutive scrapes from libIOReport Energy Model in watts.",
			[]string{"subsystem", "channel"}, nil,
		),
		descIORUVWarnTotal: prometheus.NewDesc(
			"macos_ioreport_uv_warn_instances_total",
			"Total GPU undervoltage warning instances reported by libIOReport.",
			nil, nil,
		),
		descIORUVWarnActive: prometheus.NewDesc(
			"macos_ioreport_uv_warn_active",
			"Currently active GPU undervoltage warning state reported by libIOReport.",
			nil, nil,
		),
		descIORCLTMThrottled: prometheus.NewDesc(
			"macos_ioreport_gpu_cltm_throttled",
			"Whether non-zero GPU CLTM thermal clamping residency has been observed (1) or not (0).",
			nil, nil,
		),
		descGUISessionActive: prometheus.NewDesc(
			"macos_gui_session_active",
			"Whether an interactive macOS console user desktop session is active (1) or logged out (0).",
			[]string{"console_user"}, nil,
		),
		descGUIOnConsole: prometheus.NewDesc(
			"macos_gui_session_on_console",
			"Whether the current process session is attached to the active console (1) or not (0).",
			nil, nil,
		),
		descGUILoginDone: prometheus.NewDesc(
			"macos_gui_session_login_done",
			"Whether the macOS GUI login sequence has completed (1) or not (0).",
			nil, nil,
		),
		descCollectorDuration: prometheus.NewDesc(
			"macos_sensor_exporter_collector_duration_seconds",
			"Duration of the most recent scrape for each collector in seconds.",
			[]string{"collector"}, nil,
		),
		descCollectorSuccess: prometheus.NewDesc(
			"macos_sensor_exporter_collector_success",
			"Whether the most recent scrape for each collector succeeded (1) or failed (0).",
			[]string{"collector"}, nil,
		),
		descCollectorDropped: prometheus.NewDesc(
			"macos_sensor_exporter_collector_dropped_readings_total",
			"Cumulative invalid or out-of-range readings dropped by plausibility guards.",
			[]string{"collector"}, nil,
		),
		descSelfMachPorts: prometheus.NewDesc(
			"macos_sensor_exporter_self_mach_ports",
			"Number of Mach ports currently allocated in the exporter process.",
			nil, nil,
		),
		descSelfRSSBytes: prometheus.NewDesc(
			"macos_sensor_exporter_self_resident_memory_bytes",
			"Resident memory size of the exporter process in bytes.",
			nil, nil,
		),
	}
}

// Describe sends all static v2 metric descriptors without invoking any hardware I/O.
func (c *PrometheusCollector) Describe(ch chan<- *prometheus.Desc) {
	if c.mode == MetricsModeLegacy {
		return
	}
	descs := []*prometheus.Desc{
		c.descBuildInfo,
		c.descHardwareInfo,
		c.descPerfLevelCores,
		c.descTempCelsius,
		c.descPowerWatts,
		c.descVoltageVolts,
		c.descCurrentAmperes,
		c.descFanCount,
		c.descFanRPM,
		c.descFanMode,
		c.descFanForceTest,
		c.descThermalLevel,
		c.descThermalInfo,
		c.descGPUUtilRatio,
		c.descGPUMemBytes,
		c.descGPURecoveries,
		c.descBatteryHealth,
		c.descBatteryCharge,
		c.descBatteryCycles,
		c.descBatteryMaxCycles,
		c.descBatteryTemp,
		c.descBatteryPower,
		c.descBatteryExternal,
		c.descBatteryCharging,
		c.descAdapterWatts,
		c.descAdapterVolts,
		c.descAdapterAmperes,
		c.descStorageBytes,
		c.descStorageOps,
		c.descStorageErrors,
		c.descStorageRetries,
		c.descNVMeTemp,
		c.descNVMeSpare,
		c.descNVMeSpareThresh,
		c.descNVMeUsed,
		c.descNVMeCritWarn,
		c.descNVMeMediaErrors,
		c.descNVMeDataBytes,
		c.descNVMePowerOnSec,
		c.descNVMeUnsafeSD,
		c.descIOREnergyJoules,
		c.descIORPowerWatts,
		c.descIORUVWarnTotal,
		c.descIORUVWarnActive,
		c.descIORCLTMThrottled,
		c.descGUISessionActive,
		c.descGUIOnConsole,
		c.descGUILoginDone,
		c.descCollectorDuration,
		c.descCollectorSuccess,
		c.descCollectorDropped,
		c.descSelfMachPorts,
		c.descSelfRSSBytes,
	}
	for _, d := range descs {
		ch <- d
	}
}

// Collect scrapes all enabled collectors (coalesced via singleflight) and emits metrics.
func (c *PrometheusCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	snap, drops := c.engine.CollectSnapshot(ctx)

	if c.mode == MetricsModeV2 || c.mode == MetricsModeBoth {
		c.emitV2(ch, snap, drops)
	}
	if c.mode == MetricsModeLegacy || c.mode == MetricsModeBoth {
		emitLegacy(ch, snap)
	}
}

func (c *PrometheusCollector) emitV2(ch chan<- prometheus.Metric, snap *model.Snapshot, drops map[string]uint64) {
	emitted := make(map[string]struct{}, 256)
	emit := func(dedupKey string, desc *prometheus.Desc, vt prometheus.ValueType, val float64, labels ...string) {
		if _, dup := emitted[dedupKey]; dup {
			return
		}
		emitted[dedupKey] = struct{}{}
		ch <- prometheus.MustNewConstMetric(desc, vt, val, labels...)
	}

	// Build & Hardware info
	emit("build", c.descBuildInfo, prometheus.GaugeValue, 1, c.build.Version, c.build.Commit, c.build.Date, c.build.GoVersion)
	emit("hw", c.descHardwareInfo, prometheus.GaugeValue, 1,
		snap.Hardware.Model, snap.Hardware.Chip, snap.Hardware.Family, snap.Hardware.Arch,
		snap.Hardware.OSVersion, snap.Hardware.OSBuild)

	for _, pl := range snap.Hardware.PerfLevels {
		lvl := strconv.Itoa(pl.Level)
		emit("pl_p_"+lvl, c.descPerfLevelCores, prometheus.GaugeValue, float64(pl.PhysicalCPU), lvl, pl.Name, "physical")
		emit("pl_l_"+lvl, c.descPerfLevelCores, prometheus.GaugeValue, float64(pl.LogicalCPU), lvl, pl.Name, "logical")
	}

	// Sensor readings
	for _, r := range snap.Readings {
		var desc *prometheus.Desc
		switch r.Category {
		case model.CategoryTemperature:
			desc = c.descTempCelsius
		case model.CategoryPower:
			desc = c.descPowerWatts
		case model.CategoryVoltage:
			desc = c.descVoltageVolts
		case model.CategoryCurrent:
			desc = c.descCurrentAmperes
		default:
			continue
		}
		dk := fmt.Sprintf("r|%s|%s|%s|%s|%s", r.Category, r.Source, r.Group, r.Sensor, r.Key)
		emit(dk, desc, prometheus.GaugeValue, r.Value, r.Source, r.Group, r.Sensor, r.Key)
	}

	// Fans
	if len(snap.Fans) > 0 {
		emit("fan_count", c.descFanCount, prometheus.GaugeValue, float64(len(snap.Fans)))
		for _, f := range snap.Fans {
			fi := strconv.Itoa(f.Index)
			emit("fan_cur_"+fi, c.descFanRPM, prometheus.GaugeValue, f.CurrentRPM, fi, "current")
			if f.HasMin {
				emit("fan_min_"+fi, c.descFanRPM, prometheus.GaugeValue, f.MinRPM, fi, "min")
			}
			if f.HasMax {
				emit("fan_max_"+fi, c.descFanRPM, prometheus.GaugeValue, f.MaxRPM, fi, "max")
			}
			if f.HasTarget {
				emit("fan_tgt_"+fi, c.descFanRPM, prometheus.GaugeValue, f.TargetRPM, fi, "target")
			}
			if f.Mode != "" {
				emit("fan_mode_"+fi, c.descFanMode, prometheus.GaugeValue, 1, fi, f.Mode)
			}
		}
	}
	if snap.FanForce != nil {
		emit("fan_ftst", c.descFanForceTest, prometheus.GaugeValue, boolToFloat(*snap.FanForce))
	}

	// Thermal pressure
	if snap.Thermal.Available {
		emit("therm_lvl", c.descThermalLevel, prometheus.GaugeValue, float64(snap.Thermal.Level))
		emit("therm_info", c.descThermalInfo, prometheus.GaugeValue, 1, snap.Thermal.LevelName)
	}

	// GPUs
	for _, g := range snap.GPUs {
		gi := strconv.Itoa(g.Index)
		if g.HasDeviceUtilization {
			emit("gpu_dev_"+gi, c.descGPUUtilRatio, prometheus.GaugeValue, g.DeviceUtilization, gi, g.Model, "device")
		}
		if g.HasRendererUtil {
			emit("gpu_ren_"+gi, c.descGPUUtilRatio, prometheus.GaugeValue, g.RendererUtilization, gi, g.Model, "renderer")
		}
		if g.HasTilerUtil {
			emit("gpu_til_"+gi, c.descGPUUtilRatio, prometheus.GaugeValue, g.TilerUtilization, gi, g.Model, "tiler")
		}
		if g.HasAllocatedMemory {
			emit("gpu_mem_a_"+gi, c.descGPUMemBytes, prometheus.GaugeValue, g.AllocatedMemoryBytes, gi, g.Model, "allocated")
		}
		if g.HasInUseMemory {
			emit("gpu_mem_u_"+gi, c.descGPUMemBytes, prometheus.GaugeValue, g.InUseMemoryBytes, gi, g.Model, "in_use")
		}
		if g.HasRecoveryCount {
			emit("gpu_rec_"+gi, c.descGPURecoveries, prometheus.CounterValue, float64(g.RecoveryCount), gi, g.Model)
		}
	}

	// Battery (only emitted when a real battery is present)
	if snap.Battery.Present {
		b := snap.Battery
		if b.HealthRatio > 0 {
			emit("bat_health", c.descBatteryHealth, prometheus.GaugeValue, b.HealthRatio)
		}
		emit("bat_charge", c.descBatteryCharge, prometheus.GaugeValue, b.ChargeRatio)
		emit("bat_cycles", c.descBatteryCycles, prometheus.CounterValue, float64(b.CycleCount))
		if b.DesignCycleCount > 0 {
			emit("bat_max_cycles", c.descBatteryMaxCycles, prometheus.GaugeValue, float64(b.DesignCycleCount))
		}
		if b.HasTemperature {
			emit("bat_temp", c.descBatteryTemp, prometheus.GaugeValue, b.TemperatureCelsius)
		}
		emit("bat_power", c.descBatteryPower, prometheus.GaugeValue, b.PowerWatts)
		emit("bat_ext", c.descBatteryExternal, prometheus.GaugeValue, boolToFloat(b.ExternalConnected))
		emit("bat_chg", c.descBatteryCharging, prometheus.GaugeValue, boolToFloat(b.IsCharging))
		if b.HasAdapter {
			emit("adap_w", c.descAdapterWatts, prometheus.GaugeValue, b.AdapterWatts)
			if b.AdapterVolts > 0 {
				emit("adap_v", c.descAdapterVolts, prometheus.GaugeValue, b.AdapterVolts)
			}
			if b.AdapterAmperes > 0 {
				emit("adap_a", c.descAdapterAmperes, prometheus.GaugeValue, b.AdapterAmperes)
			}
		}
	}

	// Storage & NVMe SMART
	for _, s := range snap.Storage {
		dk := s.Device + "|" + s.Model
		if s.HasIOStats {
			emit("st_br_"+dk, c.descStorageBytes, prometheus.CounterValue, float64(s.BytesReadTotal), s.Device, s.Model, "read")
			emit("st_bw_"+dk, c.descStorageBytes, prometheus.CounterValue, float64(s.BytesWrittenTotal), s.Device, s.Model, "write")
			emit("st_or_"+dk, c.descStorageOps, prometheus.CounterValue, float64(s.OpsReadTotal), s.Device, s.Model, "read")
			emit("st_ow_"+dk, c.descStorageOps, prometheus.CounterValue, float64(s.OpsWrittenTotal), s.Device, s.Model, "write")
			emit("st_er_"+dk, c.descStorageErrors, prometheus.CounterValue, float64(s.ErrorsReadTotal), s.Device, s.Model, "read")
			emit("st_ew_"+dk, c.descStorageErrors, prometheus.CounterValue, float64(s.ErrorsWrittenTotal), s.Device, s.Model, "write")
			emit("st_rr_"+dk, c.descStorageRetries, prometheus.CounterValue, float64(s.RetriesReadTotal), s.Device, s.Model, "read")
			emit("st_rw_"+dk, c.descStorageRetries, prometheus.CounterValue, float64(s.RetriesWrittenTotal), s.Device, s.Model, "write")
		}
		if s.HasSMART {
			emit("nv_t_"+dk, c.descNVMeTemp, prometheus.GaugeValue, s.TemperatureCelsius, s.Device, s.Model)
			emit("nv_sp_"+dk, c.descNVMeSpare, prometheus.GaugeValue, s.AvailableSpareRatio, s.Device, s.Model)
			emit("nv_st_"+dk, c.descNVMeSpareThresh, prometheus.GaugeValue, s.SpareThresholdRatio, s.Device, s.Model)
			emit("nv_u_"+dk, c.descNVMeUsed, prometheus.GaugeValue, s.PercentageUsedRatio, s.Device, s.Model)
			emit("nv_cw_"+dk, c.descNVMeCritWarn, prometheus.GaugeValue, float64(s.CriticalWarning), s.Device, s.Model)
			emit("nv_me_"+dk, c.descNVMeMediaErrors, prometheus.CounterValue, float64(s.MediaErrorsTotal), s.Device, s.Model)
			emit("nv_dr_"+dk, c.descNVMeDataBytes, prometheus.CounterValue, s.DataBytesReadTotal, s.Device, s.Model, "read")
			emit("nv_dw_"+dk, c.descNVMeDataBytes, prometheus.CounterValue, s.DataBytesWrittenTotal, s.Device, s.Model, "write")
			emit("nv_po_"+dk, c.descNVMePowerOnSec, prometheus.CounterValue, float64(s.PowerOnHoursTotal)*3600.0, s.Device, s.Model)
			emit("nv_us_"+dk, c.descNVMeUnsafeSD, prometheus.CounterValue, float64(s.UnsafeShutdownsTotal), s.Device, s.Model)
		}
	}

	// Opt-in IOReport
	if snap.IOReport.Available {
		for _, chData := range snap.IOReport.Energy {
			dk := chData.Subsystem + "|" + chData.Channel
			emit("ior_e_"+dk, c.descIOREnergyJoules, prometheus.CounterValue, chData.EnergyJoules, chData.Subsystem, chData.Channel)
			if chData.HasPower {
				emit("ior_p_"+dk, c.descIORPowerWatts, prometheus.GaugeValue, chData.PowerWatts, chData.Subsystem, chData.Channel)
			}
		}
		if snap.IOReport.Throttle.Available {
			emit("ior_uv_t", c.descIORUVWarnTotal, prometheus.CounterValue, float64(snap.IOReport.Throttle.UVWarnInstances))
			emit("ior_uv_a", c.descIORUVWarnActive, prometheus.GaugeValue, float64(snap.IOReport.Throttle.UVWarnActive))
			emit("ior_cltm", c.descIORCLTMThrottled, prometheus.GaugeValue, boolToFloat(snap.IOReport.Throttle.CLTMNonZero))
		}
	}

	// Opt-in GUI session
	if snap.GUISession.Available {
		user := snap.GUISession.ConsoleUser
		if user == "" {
			user = "none"
		}
		emit("gui_act", c.descGUISessionActive, prometheus.GaugeValue, boolToFloat(snap.GUISession.Active), user)
		emit("gui_con", c.descGUIOnConsole, prometheus.GaugeValue, boolToFloat(snap.GUISession.OnConsole))
		emit("gui_log", c.descGUILoginDone, prometheus.GaugeValue, boolToFloat(snap.GUISession.LoginDone))
	}

	// Self-observability
	for _, st := range snap.Collectors {
		emit("col_dur_"+st.Name, c.descCollectorDuration, prometheus.GaugeValue, st.Duration.Seconds(), st.Name)
		emit("col_ok_"+st.Name, c.descCollectorSuccess, prometheus.GaugeValue, boolToFloat(st.Success), st.Name)
		emit("col_drp_"+st.Name, c.descCollectorDropped, prometheus.CounterValue, float64(drops[st.Name]), st.Name)
	}
	if snap.Self.Available {
		emit("self_ports", c.descSelfMachPorts, prometheus.GaugeValue, float64(snap.Self.MachPortCount))
		emit("self_rss", c.descSelfRSSBytes, prometheus.GaugeValue, float64(snap.Self.ResidentMemoryBytes))
	}
}

func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
