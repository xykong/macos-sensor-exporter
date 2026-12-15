package smc

import (
	"fmt"
	"strings"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

// KeyMeta describes a discovered SMC key present on the running machine.
type KeyMeta struct {
	Key      string
	DataType string
	DataSize uint32
}

// KeySpec defines semantic metadata for a classified SMC sensor key.
type KeySpec struct {
	Key      string // printable/reversible label-safe key representation
	Category model.Category
	Group    string
	Sensor   string
	Unit     model.Unit
	LegacyID string
}

// wellKnownCommonKeys are cross-platform AppleSMC power/voltage/current rails.
var wellKnownCommonKeys = map[string]KeySpec{
	"PSTR": {Key: "PSTR", Category: model.CategoryPower, Group: "system", Sensor: "system_total", Unit: model.UnitWatts, LegacyID: "System Total"},
	"PDTR": {Key: "PDTR", Category: model.CategoryPower, Group: "system", Sensor: "dc_in", Unit: model.UnitWatts, LegacyID: "DC In"},
	"PHPC": {Key: "PHPC", Category: model.CategoryPower, Group: "system", Sensor: "heatpipe", Unit: model.UnitWatts, LegacyID: "Heatpipe"},
	"PPBR": {Key: "PPBR", Category: model.CategoryPower, Group: "battery", Sensor: "battery", Unit: model.UnitWatts, LegacyID: "Battery"},
	"PB0R": {Key: "PB0R", Category: model.CategoryPower, Group: "battery", Sensor: "battery_rail", Unit: model.UnitWatts, LegacyID: "Battery Rail"},
	"VD0R": {Key: "VD0R", Category: model.CategoryVoltage, Group: "system", Sensor: "dc_in", Unit: model.UnitVolts, LegacyID: "DC In"},
	"VP0R": {Key: "VP0R", Category: model.CategoryVoltage, Group: "system", Sensor: "12v_rail", Unit: model.UnitVolts, LegacyID: "12V Rail"},
	"ID0R": {Key: "ID0R", Category: model.CategoryCurrent, Group: "system", Sensor: "dc_in", Unit: model.UnitAmperes, LegacyID: "DC In"},
	"IB0R": {Key: "IB0R", Category: model.CategoryCurrent, Group: "battery", Sensor: "battery_rail", Unit: model.UnitAmperes, LegacyID: "Battery Rail"},
}

// wellKnownAppleSiliconTempKeys preserves verified v1.1.1 legacy descriptions for well-known
// Apple Silicon chassis/battery/airflow thermal sensors while keeping neutral keys elsewhere.
var wellKnownAppleSiliconTempKeys = map[string]KeySpec{
	"TaLP": {Key: "TaLP", Category: model.CategoryTemperature, Group: "ambient", Sensor: "ambient_talp", Unit: model.UnitCelsius, LegacyID: "Airflow Left"},
	"TaRF": {Key: "TaRF", Category: model.CategoryTemperature, Group: "ambient", Sensor: "ambient_tarf", Unit: model.UnitCelsius, LegacyID: "Airflow Right"},
	"TB0T": {Key: "TB0T", Category: model.CategoryTemperature, Group: "battery", Sensor: "battery_tb0t", Unit: model.UnitCelsius, LegacyID: "Battery"},
	"TB1T": {Key: "TB1T", Category: model.CategoryTemperature, Group: "battery", Sensor: "battery_tb1t", Unit: model.UnitCelsius, LegacyID: "Battery 1"},
	"TB2T": {Key: "TB2T", Category: model.CategoryTemperature, Group: "battery", Sensor: "battery_tb2t", Unit: model.UnitCelsius, LegacyID: "Battery 2"},
	"TH0x": {Key: "TH0x", Category: model.CategoryTemperature, Group: "nand", Sensor: "nand_th0x", Unit: model.UnitCelsius, LegacyID: "NAND"},
	"TW0P": {Key: "TW0P", Category: model.CategoryTemperature, Group: "wireless", Sensor: "wireless_tw0p", Unit: model.UnitCelsius, LegacyID: "Airport"},
}

// wellKnownIntelKeys map classic Intel Mac SMC sensors strictly gated to Intel hosts.
var wellKnownIntelKeys = map[string]KeySpec{
	"TC0P": {Key: "TC0P", Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_proximity", Unit: model.UnitCelsius, LegacyID: "CPU Proximity"},
	"TC0D": {Key: "TC0D", Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_die", Unit: model.UnitCelsius, LegacyID: "CPU Die"},
	"TC0E": {Key: "TC0E", Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_die_virtual_1", Unit: model.UnitCelsius, LegacyID: "CPU Die Virtual 1"},
	"TC0F": {Key: "TC0F", Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_die_virtual_2", Unit: model.UnitCelsius, LegacyID: "CPU Die Virtual 2"},
	"TCXC": {Key: "TCXC", Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_peci_die", Unit: model.UnitCelsius, LegacyID: "CPU PECI Die"},
	"TG0P": {Key: "TG0P", Category: model.CategoryTemperature, Group: "gpu", Sensor: "gpu_proximity", Unit: model.UnitCelsius, LegacyID: "GPU Proximity"},
	"TG0D": {Key: "TG0D", Category: model.CategoryTemperature, Group: "gpu", Sensor: "gpu_die", Unit: model.UnitCelsius, LegacyID: "GPU Die"},
	"TG1D": {Key: "TG1D", Category: model.CategoryTemperature, Group: "gpu", Sensor: "gpu_die_2", Unit: model.UnitCelsius, LegacyID: "GPU Die 2"},
	"TA0P": {Key: "TA0P", Category: model.CategoryTemperature, Group: "ambient", Sensor: "ambient_1", Unit: model.UnitCelsius, LegacyID: "Ambient 1"},
	"TA1P": {Key: "TA1P", Category: model.CategoryTemperature, Group: "ambient", Sensor: "ambient_2", Unit: model.UnitCelsius, LegacyID: "Ambient 2"},
	"Tm0P": {Key: "Tm0P", Category: model.CategoryTemperature, Group: "mainboard", Sensor: "mainboard_proximity", Unit: model.UnitCelsius, LegacyID: "Mainboard"},
	"Tp0C": {Key: "Tp0C", Category: model.CategoryTemperature, Group: "power_supply", Sensor: "psu_1", Unit: model.UnitCelsius, LegacyID: "Power Supply 1"},
	"Tp1C": {Key: "Tp1C", Category: model.CategoryTemperature, Group: "power_supply", Sensor: "psu_2", Unit: model.UnitCelsius, LegacyID: "Power Supply 2"},
	"Tp2C": {Key: "Tp2C", Category: model.CategoryTemperature, Group: "power_supply", Sensor: "psu_3", Unit: model.UnitCelsius, LegacyID: "Power Supply 3"},
	"TH0A": {Key: "TH0A", Category: model.CategoryTemperature, Group: "nand", Sensor: "drive_a", Unit: model.UnitCelsius, LegacyID: "Drive A"},
	"TH0B": {Key: "TH0B", Category: model.CategoryTemperature, Group: "nand", Sensor: "drive_b", Unit: model.UnitCelsius, LegacyID: "Drive B"},
	"TH0x": {Key: "TH0x", Category: model.CategoryTemperature, Group: "nand", Sensor: "drive_max", Unit: model.UnitCelsius, LegacyID: "Drive Max"},
	"PC0C": {Key: "PC0C", Category: model.CategoryPower, Group: "cpu", Sensor: "cpu_core", Unit: model.UnitWatts, LegacyID: "CPU Core"},
	"PCPC": {Key: "PCPC", Category: model.CategoryPower, Group: "cpu", Sensor: "cpu_package_core", Unit: model.UnitWatts, LegacyID: "CPU Package Core"},
	"PCPG": {Key: "PCPG", Category: model.CategoryPower, Group: "gpu", Sensor: "cpu_package_gpu", Unit: model.UnitWatts, LegacyID: "CPU Package GPU"},
	"PCPT": {Key: "PCPT", Category: model.CategoryPower, Group: "cpu", Sensor: "cpu_package_total", Unit: model.UnitWatts, LegacyID: "CPU Package Total"},
	"PC0R": {Key: "PC0R", Category: model.CategoryPower, Group: "cpu", Sensor: "cpu_rail", Unit: model.UnitWatts, LegacyID: "CPU Computing High Side"},
	"PG0R": {Key: "PG0R", Category: model.CategoryPower, Group: "gpu", Sensor: "gpu_rail", Unit: model.UnitWatts, LegacyID: "GPU Rail"},
	"VC0C": {Key: "VC0C", Category: model.CategoryVoltage, Group: "cpu", Sensor: "cpu_core", Unit: model.UnitVolts, LegacyID: "CPU Core"},
	"IC0C": {Key: "IC0C", Category: model.CategoryCurrent, Group: "cpu", Sensor: "cpu_core", Unit: model.UnitAmperes, LegacyID: "CPU Core"},
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'A' && b <= 'F') || (b >= 'a' && b <= 'f')
}

// isSensorTempType checks whether an SMC type is a valid temperature representation.
// Apple Silicon thermal sensors use flt or sp78; Intel uses sp78/flt/sp87/fp88.
// Rejecting raw ui*/hex_/ch8* eliminates corrupt pseudo-temperature keys (e.g. 59701 °C).
func isSensorTempType(dataType string, isAppleSilicon bool) bool {
	t := NormalizeType(dataType)
	if isAppleSilicon {
		return t == "flt" || t == "sp78"
	}
	return t == "sp78" || t == "flt" || t == "sp87" || t == "fp88"
}

// isSensorRailType checks valid float/fixed-point numeric types for power/voltage/current rails.
func isSensorRailType(dataType string) bool {
	t := NormalizeType(dataType)
	if t == "flt" || t == "ioft" {
		return true
	}
	_, ok := fixedPointTypes[t]
	return ok
}

// ClassifyKey maps a discovered hardware SMC key to a strongly-typed semantic KeySpec,
// strictly isolating Intel vs Apple Silicon namespaces so cross-arch phantom keys never leak.
func ClassifyKey(meta KeyMeta, fam platform.Family, discoverAll bool) (KeySpec, bool) {
	k := meta.Key
	if len(k) != 4 {
		return KeySpec{}, false
	}

	// Common rails (power/voltage/current)
	if spec, ok := wellKnownCommonKeys[k]; ok && isSensorRailType(meta.DataType) {
		return spec, true
	}

	if fam.IsAppleSilicon() {
		return classifyAppleSiliconKey(meta, discoverAll)
	}
	return classifyIntelKey(meta, discoverAll)
}

func classifyAppleSiliconKey(meta KeyMeta, discoverAll bool) (KeySpec, bool) {
	k := meta.Key
	safeK := SafeKeyLabel(k)
	lowerK := strings.ToLower(safeK)
	dt := meta.DataType

	if spec, ok := wellKnownAppleSiliconTempKeys[k]; ok && isSensorTempType(dt, true) {
		return spec, true
	}

	// Temperatures on Apple Silicon: strictly flt or sp78.
	// Use neutral key-preserving identifiers for Tp*/Te*/Tc* rather than assuming
	// performance/efficiency core tiers (which vary across M1..M5 Super/Perf/Eff topologies
	// and can expose multiple sensors per core).
	if k[0] == 'T' && isSensorTempType(dt, true) {
		switch k[1] {
		case 'p':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_tp_" + lowerK, Unit: model.UnitCelsius, LegacyID: "CPU Thermal " + safeK}, true
		case 'e':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_te_" + lowerK, Unit: model.UnitCelsius, LegacyID: "CPU Thermal " + safeK}, true
		case 'c':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "cpu", Sensor: "cpu_cluster_" + lowerK, Unit: model.UnitCelsius, LegacyID: "CPU Cluster " + safeK}, true
		case 'g':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "gpu", Sensor: "gpu_" + lowerK, Unit: model.UnitCelsius, LegacyID: "GPU " + safeK}, true
		case 'H', 'N':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "nand", Sensor: "nand_" + lowerK, Unit: model.UnitCelsius, LegacyID: "NAND " + safeK}, true
		case 'B':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "battery", Sensor: "battery_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Battery " + safeK}, true
		case 'a', 'A':
			// Apple Silicon Ta0* keys are SoC/ANE die sensors; TaL*/TaR*/TaT*/TA* are airflow/ambient.
			if k[1] == 'a' && k[2] >= '0' && k[2] <= '9' {
				return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "soc", Sensor: "soc_" + lowerK, Unit: model.UnitCelsius, LegacyID: "SoC " + safeK}, true
			}
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "ambient", Sensor: "ambient_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Airflow " + safeK}, true
		case 'm', 'M':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "mainboard", Sensor: "mainboard_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Mainboard " + safeK}, true
		case 'I', 'T':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "thunderbolt", Sensor: "thunderbolt_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Thunderbolt " + safeK}, true
		case 'W':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "wireless", Sensor: "wireless_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Wireless " + safeK}, true
		default:
			if discoverAll {
				return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "other", Sensor: "smc_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Temperature " + safeK}, true
			}
		}
		return KeySpec{}, false
	}

	// Power / Voltage / Current rails on Apple Silicon
	if isSensorRailType(dt) {
		switch k[0] {
		case 'P':
			if k[1] == 'H' || k[1] == 'D' || k[1] == 'S' || k[1] == 'C' || k[1] == 'G' || k[1] == 'M' || discoverAll {
				return KeySpec{Key: safeK, Category: model.CategoryPower, Group: inferRailGroup(k), Sensor: "power_" + lowerK, Unit: model.UnitWatts, LegacyID: "Power " + safeK}, true
			}
		case 'V':
			if k[1] == 'D' || k[1] == 'P' || k[1] == 'C' || k[1] == 'B' || discoverAll {
				return KeySpec{Key: safeK, Category: model.CategoryVoltage, Group: inferRailGroup(k), Sensor: "voltage_" + lowerK, Unit: model.UnitVolts, LegacyID: "Voltage " + safeK}, true
			}
		case 'I':
			if k[1] == 'D' || k[1] == 'B' || k[1] == 'C' || k[1] == 'M' || discoverAll {
				return KeySpec{Key: safeK, Category: model.CategoryCurrent, Group: inferRailGroup(k), Sensor: "current_" + lowerK, Unit: model.UnitAmperes, LegacyID: "Current " + safeK}, true
			}
		}
	}

	return KeySpec{}, false
}

func classifyIntelKey(meta KeyMeta, discoverAll bool) (KeySpec, bool) {
	k := meta.Key
	safeK := SafeKeyLabel(k)
	lowerK := strings.ToLower(safeK)
	dt := meta.DataType

	if spec, ok := wellKnownIntelKeys[k]; ok {
		if spec.Category == model.CategoryTemperature && isSensorTempType(dt, false) {
			return spec, true
		}
		if spec.Category != model.CategoryTemperature && isSensorRailType(dt) {
			return spec, true
		}
		return KeySpec{}, false
	}

	// Intel per-core CPU temperatures strictly limited to hex core index (TC0C..TCFC).
	if k[0] == 'T' && k[1] == 'C' && isHexDigit(k[2]) && (k[3] == 'C' || k[3] == 'c') && isSensorTempType(dt, false) {
		return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "cpu", Sensor: fmt.Sprintf("cpu_core_%s", lowerK), Unit: model.UnitCelsius, LegacyID: "CPU Core " + safeK}, true
	}

	// Intel PCIe slot temperatures strictly limited to hex slot index (Te0T..TeFT / Te0S..TeFS).
	if k[0] == 'T' && k[1] == 'e' && isHexDigit(k[2]) && (k[3] == 'T' || k[3] == 'S') && isSensorTempType(dt, false) {
		return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "pcie", Sensor: "pcie_" + lowerK, Unit: model.UnitCelsius, LegacyID: "PCIe Slot " + safeK}, true
	}

	// Intel memory DIMM / heatsink / power supply temperatures
	if k[0] == 'T' && isSensorTempType(dt, false) {
		switch k[1] {
		case 'M':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "memory", Sensor: "memory_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Memory " + safeK}, true
		case 'h':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "heatsink", Sensor: "heatsink_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Heatsink " + safeK}, true
		case 'p':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "power_supply", Sensor: "psu_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Power Supply " + safeK}, true
		case 'G':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "gpu", Sensor: "gpu_" + lowerK, Unit: model.UnitCelsius, LegacyID: "GPU " + safeK}, true
		case 'H':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "nand", Sensor: "drive_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Drive " + safeK}, true
		case 'A':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "ambient", Sensor: "ambient_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Ambient " + safeK}, true
		case 'B':
			return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "battery", Sensor: "battery_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Battery " + safeK}, true
		default:
			if discoverAll {
				return KeySpec{Key: safeK, Category: model.CategoryTemperature, Group: "other", Sensor: "smc_" + lowerK, Unit: model.UnitCelsius, LegacyID: "Temperature " + safeK}, true
			}
		}
	}

	if discoverAll && isSensorRailType(dt) {
		switch k[0] {
		case 'P':
			return KeySpec{Key: safeK, Category: model.CategoryPower, Group: inferRailGroup(k), Sensor: "power_" + lowerK, Unit: model.UnitWatts, LegacyID: "Power " + safeK}, true
		case 'V':
			return KeySpec{Key: safeK, Category: model.CategoryVoltage, Group: inferRailGroup(k), Sensor: "voltage_" + lowerK, Unit: model.UnitVolts, LegacyID: "Voltage " + safeK}, true
		case 'I':
			return KeySpec{Key: safeK, Category: model.CategoryCurrent, Group: inferRailGroup(k), Sensor: "current_" + lowerK, Unit: model.UnitAmperes, LegacyID: "Current " + safeK}, true
		}
	}

	return KeySpec{}, false
}

func inferRailGroup(key string) string {
	if len(key) < 2 {
		return "other"
	}
	switch key[1] {
	case 'C':
		return "cpu"
	case 'G':
		return "gpu"
	case 'B':
		return "battery"
	case 'M':
		return "memory"
	case 'H', 'D', 'S', 'P':
		return "system"
	default:
		return "other"
	}
}
