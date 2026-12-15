package model

import (
	"context"
	"math"
	"time"
)

// Category classifies hardware sensor readings.
type Category string

const (
	CategoryTemperature Category = "temperature"
	CategoryPower       Category = "power"
	CategoryVoltage     Category = "voltage"
	CategoryCurrent     Category = "current"
	CategoryFan         Category = "fan"
)

// Unit represents standard Prometheus base units.
type Unit string

const (
	UnitCelsius Unit = "celsius"
	UnitWatts   Unit = "watts"
	UnitVolts   Unit = "volts"
	UnitAmperes Unit = "amperes"
	UnitRPM     Unit = "rpm"
)

// Reading is a strongly-typed hardware sensor reading with zero string round-tripping.
type Reading struct {
	Category Category `json:"category"`
	Source   string   `json:"source"`   // "smc", "hid"
	Group    string   `json:"group"`    // "cpu", "gpu", "soc", "pmu", "nand", "battery", "system", "ambient", "power_supply", "thunderbolt", "pcie", "other"
	Sensor   string   `json:"sensor"`   // normalized semantic sensor name
	Key      string   `json:"key"`      // raw hardware key or stable HID service identifier
	Value    float64  `json:"value"`    // decoded numeric value
	Unit     Unit     `json:"unit"`     // base unit
	LegacyID string   `json:"legacyId"` // human description for legacy v1 compatibility
}

// FanReading describes one physical cooling fan with explicit per-field validity.
type FanReading struct {
	Index      int     `json:"index"` // 1-based fan index
	CurrentRPM float64 `json:"currentRpm,omitempty"`
	MinRPM     float64 `json:"minRpm,omitempty"`
	MaxRPM     float64 `json:"maxRpm,omitempty"`
	TargetRPM  float64 `json:"targetRpm,omitempty"`
	HasCurrent bool    `json:"hasCurrent,omitempty"`
	HasMin     bool    `json:"hasMin,omitempty"`
	HasMax     bool    `json:"hasMax,omitempty"`
	HasTarget  bool    `json:"hasTarget,omitempty"`
	Mode       string  `json:"mode,omitempty"` // "auto", "manual", or ""
}

// PerfLevel describes a CPU performance tier from sysctl hw.perflevelN.*.
type PerfLevel struct {
	Level       int    `json:"level"`
	Name        string `json:"name"`
	PhysicalCPU int    `json:"physicalCpu"`
	LogicalCPU  int    `json:"logicalCpu"`
}

// HardwareInfo captures static host hardware and OS identity.
type HardwareInfo struct {
	Model      string      `json:"model"`
	Chip       string      `json:"chip"`
	Family     string      `json:"family"`
	Arch       string      `json:"arch"`
	OSVersion  string      `json:"osVersion"`
	OSBuild    string      `json:"osBuild"`
	PerfLevels []PerfLevel `json:"perfLevels,omitempty"`
}

// ThermalInfo captures macOS thermal pressure state (0=Nominal..4=Sleeping).
type ThermalInfo struct {
	Available bool   `json:"available"`
	Level     uint64 `json:"level"`
	LevelName string `json:"levelName"`
}

// GPUInfo captures IOAccelerator / AGXAccelerator telemetry with stable registry ID.
type GPUInfo struct {
	ID                   string  `json:"id"` // stable IORegistry entry ID (hex)
	HasStableID          bool    `json:"hasStableId"`
	Index                int     `json:"index"`
	Model                string  `json:"model"`
	DeviceUtilization    float64 `json:"deviceUtilization"`    // 0..1
	RendererUtilization  float64 `json:"rendererUtilization"`  // 0..1
	TilerUtilization     float64 `json:"tilerUtilization"`     // 0..1
	AllocatedMemoryBytes float64 `json:"allocatedMemoryBytes"` // bytes
	InUseMemoryBytes     float64 `json:"inUseMemoryBytes"`     // bytes
	RecoveryCount        uint64  `json:"recoveryCount"`        // GPU hang/reset counter
	HasDeviceUtilization bool    `json:"hasDeviceUtilization"`
	HasRendererUtil      bool    `json:"hasRendererUtil"`
	HasTilerUtil         bool    `json:"hasTilerUtil"`
	HasAllocatedMemory   bool    `json:"hasAllocatedMemory"`
	HasInUseMemory       bool    `json:"hasInUseMemory"`
	HasRecoveryCount     bool    `json:"hasRecoveryCount"`
}

// BatteryInfo captures AppleSmartBattery & USB-C PD adapter telemetry with per-field validity.
// Present is false on desktop Macs (Mac Studio, Mac Pro, Mac mini).
type BatteryInfo struct {
	Present              bool    `json:"present"`
	ExternalConnected    bool    `json:"externalConnected"`
	IsCharging           bool    `json:"isCharging"`
	FullyCharged         bool    `json:"fullyCharged"`
	CycleCount           uint64  `json:"cycleCount"`
	DesignCycleCount     uint64  `json:"designCycleCount"`
	RawMaxCapacitymAh    float64 `json:"rawMaxCapacityMah"`
	DesignCapacitymAh    float64 `json:"designCapacityMah"`
	CurrentCapacitymAh   float64 `json:"currentCapacityMah"`
	HealthRatio          float64 `json:"healthRatio"` // rawMax / design
	ChargeRatio          float64 `json:"chargeRatio"` // current / rawMax
	TemperatureCelsius   float64 `json:"temperatureCelsius"`
	PowerWatts           float64 `json:"powerWatts"`
	AdapterWatts         float64 `json:"adapterWatts"`
	AdapterVolts         float64 `json:"adapterVolts"`
	AdapterAmperes       float64 `json:"adapterAmperes"`
	HasExternalConnected bool    `json:"hasExternalConnected"`
	HasIsCharging        bool    `json:"hasIsCharging"`
	HasFullyCharged      bool    `json:"hasFullyCharged"`
	HasCycleCount        bool    `json:"hasCycleCount"`
	HasDesignCycleCount  bool    `json:"hasDesignCycleCount"`
	HasRawMaxCapacity    bool    `json:"hasRawMaxCapacity"`
	HasDesignCapacity    bool    `json:"hasDesignCapacity"`
	HasCurrentCapacity   bool    `json:"hasCurrentCapacity"`
	HasHealthRatio       bool    `json:"hasHealthRatio"`
	HasChargeRatio       bool    `json:"hasChargeRatio"`
	HasTemperature       bool    `json:"hasTemperature"`
	HasPower             bool    `json:"hasPower"`
	HasAdapter           bool    `json:"hasAdapter"`
	HasAdapterWatts      bool    `json:"hasAdapterWatts"`
	HasAdapterVolts      bool    `json:"hasAdapterVolts"`
	HasAdapterAmperes    bool    `json:"hasAdapterAmperes"`
}

// StorageDeviceInfo captures IOBlockStorageDriver statistics and optional NVMe SMART telemetry
// with stable identity and per-field validity so absent properties never reset counters to zero.
type StorageDeviceInfo struct {
	ID                  string `json:"id"` // stable IORegistry entry ID (hex)
	HasStableID         bool   `json:"hasStableId"`
	Device              string `json:"device"` // BSD name or reg_<id>
	Model               string `json:"model"`
	BytesReadTotal      uint64 `json:"bytesReadTotal"`
	BytesWrittenTotal   uint64 `json:"bytesWrittenTotal"`
	OpsReadTotal        uint64 `json:"opsReadTotal"`
	OpsWrittenTotal     uint64 `json:"opsWrittenTotal"`
	ErrorsReadTotal     uint64 `json:"errorsReadTotal"`
	ErrorsWrittenTotal  uint64 `json:"errorsWrittenTotal"`
	RetriesReadTotal    uint64 `json:"retriesReadTotal"`
	RetriesWrittenTotal uint64 `json:"retriesWrittenTotal"`
	HasIOStats          bool   `json:"hasIoStats"`
	HasBytesRead        bool   `json:"hasBytesRead"`
	HasBytesWritten     bool   `json:"hasBytesWritten"`
	HasOpsRead          bool   `json:"hasOpsRead"`
	HasOpsWritten       bool   `json:"hasOpsWritten"`
	HasErrorsRead       bool   `json:"hasErrorsRead"`
	HasErrorsWritten    bool   `json:"hasErrorsWritten"`
	HasRetriesRead      bool   `json:"hasRetriesRead"`
	HasRetriesWritten   bool   `json:"hasRetriesWritten"`

	// NVMe SMART fields (populated when device supports NVMe SMART).
	HasSMART              bool    `json:"hasSmart"`
	HasSMARTTemperature   bool    `json:"hasSmartTemperature"`
	TemperatureCelsius    float64 `json:"temperatureCelsius,omitempty"`
	AvailableSpareRatio   float64 `json:"availableSpareRatio,omitempty"` // 0..1
	SpareThresholdRatio   float64 `json:"spareThresholdRatio,omitempty"` // 0..1
	PercentageUsedRatio   float64 `json:"percentageUsedRatio,omitempty"` // 0..1+ (1.0 = 100% rated wear)
	CriticalWarning       uint8   `json:"criticalWarning,omitempty"`
	MediaErrorsTotal      float64 `json:"mediaErrorsTotal,omitempty"`      // full 128-bit decoded value
	DataBytesWrittenTotal float64 `json:"dataBytesWrittenTotal,omitempty"` // full 128-bit NVMe SMART lifetime bytes written
	DataBytesReadTotal    float64 `json:"dataBytesReadTotal,omitempty"`    // full 128-bit NVMe SMART lifetime bytes read
	PowerOnHoursTotal     float64 `json:"powerOnHoursTotal,omitempty"`     // full 128-bit decoded value
	UnsafeShutdownsTotal  float64 `json:"unsafeShutdownsTotal,omitempty"`  // full 128-bit decoded value
}

// IOReportEnergyChannel represents a monotonic energy counter from libIOReport.
type IOReportEnergyChannel struct {
	Subsystem    string  `json:"subsystem"`    // e.g. "gpu", "cpu", "ane", "dram", "other"
	Channel      string  `json:"channel"`      // normalized human-readable channel name
	ChannelID    string  `json:"channelId"`    // deterministic 16-hex 64-bit source identity (restart-safe)
	EnergyJoules float64 `json:"energyJoules"` // cumulative joules
	PowerWatts   float64 `json:"powerWatts"`   // derived delta watts across valid interval
	HasPower     bool    `json:"hasPower"`
	Active       bool    `json:"active"` // true when positive cumulative energy observed
}

// IOReportThrottleInfo represents GPU CLTM / UVWarn counters with per-field validity.
type IOReportThrottleInfo struct {
	Available          bool   `json:"available"`
	HasUVWarnInstances bool   `json:"hasUvWarnInstances"`
	HasUVWarnActive    bool   `json:"hasUvWarnActive"`
	HasCLTM            bool   `json:"hasCltm"`
	UVWarnInstances    uint64 `json:"uvWarnInstances"`
	UVWarnActive       uint64 `json:"uvWarnActive"`
	CLTMStatesCount    int    `json:"cltmStatesCount"`
	CLTMClampStates    int    `json:"cltmClampStates"`
	CLTMThrottledTicks uint64 `json:"cltmThrottledTicks"` // cumulative residency ticks across verified clamp states only (excludes OFF/NO_CLTM)
	CLTMIntervalActive bool   `json:"cltmIntervalActive"` // true if verified clamp residency increased in last interval
	HasCLTMInterval    bool   `json:"hasCltmInterval"`
}

// IOReportData aggregates opt-in libIOReport telemetry.
type IOReportData struct {
	Available         bool                    `json:"available"`
	Energy            []IOReportEnergyChannel `json:"energy,omitempty"`
	Throttle          IOReportThrottleInfo    `json:"throttle"`
	OverflowCount     uint64                  `json:"overflowCount,omitempty"`
	OverflowSaturated bool                    `json:"overflowSaturated,omitempty"`
	ResetOverflow     bool                    `json:"resetOverflow,omitempty"`
}

// GUISessionInfo captures active macOS console GUI session status with explicit per-field validity.
// ConsoleUser and ConsoleUID are omitted unless ExportUser is explicitly enabled.
type GUISessionInfo struct {
	Available             bool   `json:"available"`
	Active                bool   `json:"active"`
	ConsoleUser           string `json:"consoleUser,omitempty"`
	ConsoleUID            uint32 `json:"consoleUid,omitempty"`
	HasConsoleUser        bool   `json:"hasConsoleUser"`
	ExportUser            bool   `json:"exportUser"`
	HasCGSession          bool   `json:"hasCgSession"`
	HasOnConsole          bool   `json:"hasOnConsole"`
	OnConsole             bool   `json:"onConsole"`
	HasLoginDone          bool   `json:"hasLoginDone"`
	LoginDone             bool   `json:"loginDone"`
	SessionUID            uint32 `json:"sessionUid,omitempty"`
	HasSessionUID         bool   `json:"hasSessionUid"`
	SessionMatchesConsole bool   `json:"sessionMatchesConsole"`
}

// SelfStats captures the exporter's own Mach port and memory footprint.
type SelfStats struct {
	Available           bool   `json:"available"`
	MachPortCount       uint64 `json:"machPortCount"`
	ResidentMemoryBytes uint64 `json:"residentMemoryBytes"`
}

// CollectorStats records per-collector execution timing, outcome, and dropped/truncated counts.
type CollectorStats struct {
	Name            string        `json:"name"`
	Duration        time.Duration `json:"duration"`
	Success         bool          `json:"success"`
	Error           string        `json:"error,omitempty"`
	DroppedReadings uint64        `json:"droppedReadings,omitempty"`
	Truncated       bool          `json:"truncated,omitempty"`
}

// Snapshot holds one complete, coherent scrape across all enabled collectors.
type Snapshot struct {
	Generation   uint64              `json:"generation"`
	CollectedAt  time.Time           `json:"collectedAt"`
	Hardware     HardwareInfo        `json:"hardware"`
	Readings     []Reading           `json:"readings,omitempty"`
	SMCTrunc     bool                `json:"smcTruncated,omitempty"`
	HIDTrunc     bool                `json:"hidTruncated,omitempty"`
	FanCount     int                 `json:"fanCount,omitempty"`
	HasFanCount  bool                `json:"hasFanCount,omitempty"`
	Fans         []FanReading        `json:"fans,omitempty"`
	FanForce     *bool               `json:"fanForce,omitempty"`
	Thermal      ThermalInfo         `json:"thermal"`
	GPUs         []GPUInfo           `json:"gpus,omitempty"`
	GPUTrunc     bool                `json:"gpuTruncated,omitempty"`
	Battery      BatteryInfo         `json:"battery"`
	Storage      []StorageDeviceInfo `json:"storage,omitempty"`
	StorageTrunc bool                `json:"storageTruncated,omitempty"`
	IOReport     IOReportData        `json:"ioreport"`
	GUISession   GUISessionInfo      `json:"guiSession"`
	Self         SelfStats           `json:"self"`
	Collectors   []CollectorStats    `json:"collectors,omitempty"`
}

// Collector is implemented by every modular hardware/platform telemetry collector.
type Collector interface {
	Name() string
	DefaultEnabled() bool
	Collect(ctx context.Context, snap *Snapshot) (dropped uint64, err error)
}

// GuardThresholds defines domain plausibility bounds to reject sentinel or cross-arch corrupt readings.
const (
	MinTempCelsius  = 5.0
	MaxTempCelsius  = 130.0
	MinPowerWatts   = 0.001
	MaxPowerWatts   = 1500.0
	MinVoltageVolts = 0.1
	MaxVoltageVolts = 60.0
	MinCurrentAmps  = 0.001
	MaxCurrentAmps  = 200.0
	MinFanRPM       = 0.0
	MaxFanRPM       = 20000.0
)

// ValidateReading enforces finite numeric and domain-specific physical bounds.
func ValidateReading(cat Category, val float64) (bool, string) {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return false, "non_finite"
	}
	switch cat {
	case CategoryTemperature:
		if val == -127.0 || val == 127.0 || val == 128.0 {
			return false, "sentinel"
		}
		if val < MinTempCelsius || val > MaxTempCelsius {
			return false, "out_of_range"
		}
		return true, ""
	case CategoryPower:
		if val < 0 {
			val = -val
		}
		if val < MinPowerWatts || val > MaxPowerWatts {
			return false, "out_of_range"
		}
		return true, ""
	case CategoryVoltage:
		if val < MinVoltageVolts || val > MaxVoltageVolts {
			return false, "out_of_range"
		}
		return true, ""
	case CategoryCurrent:
		if val < 0 {
			val = -val
		}
		if val < MinCurrentAmps || val > MaxCurrentAmps {
			return false, "out_of_range"
		}
		return true, ""
	case CategoryFan:
		if val < MinFanRPM || val > MaxFanRPM {
			return false, "out_of_range"
		}
		return true, ""
	default:
		return true, ""
	}
}
