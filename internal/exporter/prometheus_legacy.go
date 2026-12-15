package exporter

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

var legacyDigitRe = regexp.MustCompile(`[0-9]+`)

// emitLegacy provides backward-compatible v1.x sensor_* metrics for dashboards
// migrating gradually from v1 to v2 (--metrics-mode=legacy or --metrics-mode=both).
// All metrics are strictly deduplicated by family and label signature to prevent
// Prometheus HTTP 500 registry collisions.
func emitLegacy(ch chan<- prometheus.Metric, snap *model.Snapshot) {
	// Track label structure per metric family so mixed labeled/unlabeled families never occur.
	familyHasIndex := make(map[string]bool, 64)
	emitted := make(map[string]struct{}, 256)

	emitOne := func(name, help, index string, val float64) {
		hasIdx := index != ""
		if prev, exists := familyHasIndex[name]; exists && prev != hasIdx {
			return
		}
		familyHasIndex[name] = hasIdx

		sig := name + "|" + index
		if _, dup := emitted[sig]; dup {
			return
		}
		emitted[sig] = struct{}{}

		constLabels := prometheus.Labels{}
		if hasIdx {
			constLabels["index"] = index
		}
		desc := prometheus.NewDesc(name, help, nil, constLabels)
		ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, val)
	}

	for _, r := range snap.Readings {
		descText := r.LegacyID
		if descText == "" {
			descText = r.Sensor
		}
		name, help, idx := legacyMetricMeta(r.Category, descText)
		emitOne(name, help, idx, r.Value)
	}

	if len(snap.Fans) > 0 {
		emitOne("sensor_fans_fan_count", "Fans Fan Count", "", float64(len(snap.Fans)))
		for _, f := range snap.Fans {
			idx := strconv.Itoa(f.Index)
			emitOne("sensor_fan_current_speed_rpm", "Fan Current Speed", idx, f.CurrentRPM)
			if f.HasMin {
				emitOne("sensor_fan_minimal_speed_rpm", "Fan Minimal Speed", idx, f.MinRPM)
			}
			if f.HasMax {
				emitOne("sensor_fan_maximum_speed_rpm", "Fan Maximum Speed", idx, f.MaxRPM)
			}
			if f.HasTarget {
				emitOne("sensor_fan_target_speed_rpm", "Fan Target Speed", idx, f.TargetRPM)
			}
		}
	}
}

func legacyMetricMeta(cat model.Category, description string) (name, help, index string) {
	catLabel := legacyCategoryLabel(cat)
	unitSuffix := legacyUnitSuffix(cat)

	help = catLabel + " " + description
	idxMatches := legacyDigitRe.FindAllStringIndex(description, -1)
	if len(idxMatches) == 1 && idxMatches[0][0] > 0 {
		index = description[idxMatches[0][0]:idxMatches[0][1]]
		help = description[:idxMatches[0][0]] + description[idxMatches[0][1]:]
	}

	help = strings.TrimSpace(strings.ReplaceAll(help, "  ", " "))
	fq := strings.ToLower(help)
	replacer := strings.NewReplacer(" ", "_", ".", "_", "-", "_", "(", "", ")", "", "/", "_")
	fq = replacer.Replace(fq)
	for strings.Contains(fq, "__") {
		fq = strings.ReplaceAll(fq, "__", "_")
	}
	fq = strings.Trim(fq, "_")
	name = "sensor_" + fq + unitSuffix
	return name, help, index
}

func legacyCategoryLabel(cat model.Category) string {
	switch cat {
	case model.CategoryTemperature:
		return "Temperature"
	case model.CategoryPower:
		return "Power"
	case model.CategoryVoltage:
		return "Voltage"
	case model.CategoryCurrent:
		return "Current"
	case model.CategoryFan:
		return "Fans"
	default:
		return "Sensor"
	}
}

func legacyUnitSuffix(cat model.Category) string {
	switch cat {
	case model.CategoryTemperature:
		return "_celsius"
	case model.CategoryPower:
		return "_watt"
	case model.CategoryVoltage:
		return "_volts"
	case model.CategoryCurrent:
		return "_amperes"
	case model.CategoryFan:
		return "_rpm"
	default:
		return ""
	}
}
