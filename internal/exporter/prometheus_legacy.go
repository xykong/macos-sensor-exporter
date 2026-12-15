package exporter

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

var legacyDigitRe = regexp.MustCompile(`[0-9]+`)

// LegacyCollector is an unchecked Prometheus collector emitting backward-compatible
// v1.x sensor_* metrics for gradual dashboard migration (--metrics-mode=legacy or both).
// Being registered separately from V2Collector satisfies prometheus.NewPedanticRegistry().
type LegacyCollector struct {
	engine *Engine
}

// NewLegacyCollector constructs an unchecked v1-compatible collector backed by Engine.
func NewLegacyCollector(engine *Engine) *LegacyCollector {
	return &LegacyCollector{engine: engine}
}

// Describe intentionally sends no descriptors so Prometheus treats LegacyCollector
// as an unchecked dynamic collector.
func (c *LegacyCollector) Describe(_ chan<- *prometheus.Desc) {}

// Collect retrieves the shared generation snapshot and emits canonicalized legacy metrics.
// Because legacy mode has no collector-health gauges, if no usable legacy metrics are
// emitted while any collector reported an error (even if non-legacy collectors such as
// `self` succeeded), Collect emits an explicit InvalidMetric -> HTTP 500 under HTTPErrorOnError.
func (c *LegacyCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	pub, err := c.engine.CollectSnapshot(ctx)
	if err != nil {
		desc := prometheus.NewDesc("sensor_legacy_scrape_error", "Legacy scrape error.", nil, nil)
		ch <- prometheus.NewInvalidMetric(desc, err)
		return
	}

	emitted := emitLegacy(ch, pub.Snapshot)
	if emitted == 0 {
		var failed []string
		for _, st := range pub.Snapshot.Collectors {
			if !st.Success {
				failed = append(failed, st.Name)
			}
		}
		if len(failed) > 0 {
			desc := prometheus.NewDesc("sensor_legacy_scrape_error", "Legacy scrape error.", nil, nil)
			ch <- prometheus.NewInvalidMetric(desc, fmt.Errorf("no legacy metrics emitted; collector failure(s): %s", strings.Join(failed, ",")))
		}
	}
}

// emitLegacy provides backward-compatible v1.x sensor_* metrics with canonicalized
// per-family HELP strings, explicit collision resolution, and zero panics.
// Returns the number of valid legacy metrics emitted.
func emitLegacy(ch chan<- prometheus.Metric, snap *model.Snapshot) int {
	// Track label structure and canonical HELP per metric family so mixed label sets
	// or case-divergent HELP strings (e.g. GPU Tg0C vs GPU Tg1c) never fail gather.
	familyHasIndex := make(map[string]bool, 64)
	familyHelp := make(map[string]string, 64)
	emitted := make(map[string]struct{}, 256)
	emittedCount := 0

	emitOne := func(name, help, index, fallbackKey string, val float64) {
		name = sanitizeLegacyMetricName(name)
		hasIdx := index != ""
		if prev, exists := familyHasIndex[name]; exists && prev != hasIdx {
			// Avoid mixed labeled/unlabeled series in the same family.
			if prev {
				index = fallbackKey
				if index == "" {
					index = "default"
				}
				hasIdx = true
			} else {
				return
			}
		} else {
			familyHasIndex[name] = hasIdx
		}

		// Canonicalize HELP per family name so e.g. "GPU Tg0C" and "GPU Tg1c" never conflict.
		canonicalHelp, ok := familyHelp[name]
		if !ok {
			canonicalHelp = sanitizeLabel(help)
			familyHelp[name] = canonicalHelp
		}

		sig := name + "|" + index
		if _, dup := emitted[sig]; dup {
			// Resolve genuine key collisions explicitly when possible instead of silent drop.
			if hasIdx && fallbackKey != "" {
				altIdx := index + "_" + sanitizeLegacyToken(fallbackKey)
				altSig := name + "|" + altIdx
				if _, dup2 := emitted[altSig]; !dup2 {
					index = altIdx
					sig = altSig
				} else {
					return
				}
			} else {
				return
			}
		}
		emitted[sig] = struct{}{}

		constLabels := prometheus.Labels{}
		if hasIdx {
			constLabels["index"] = sanitizeLabel(index)
		}
		desc := prometheus.NewDesc(name, canonicalHelp, nil, constLabels)
		if emitSafeConstMetric(ch, desc, prometheus.GaugeValue, val) {
			emittedCount++
		}
	}

	// Collect SMC TB0T..TB9T battery temperature readings separately to preserve the exact
	// v1.1.1 fixed wildcard slot + explicit override index contract:
	//   1) Readable TB<d>T (d=0..9) populates fixed 1-based slot d+1 (1..10) without renumbering.
	//   2) Readable TB1T overwrites slot 1; readable TB2T overwrites slot 2.
	tbVals := make(map[int]float64, 10)

	for _, r := range snap.Readings {
		if r.Source == "smc" && r.Category == model.CategoryTemperature &&
			len(r.Key) == 4 && r.Key[0] == 'T' && r.Key[1] == 'B' &&
			r.Key[2] >= '0' && r.Key[2] <= '9' && r.Key[3] == 'T' {
			tbVals[int(r.Key[2]-'0')] = r.Value
			continue
		}
		descText := r.LegacyID
		if descText == "" {
			descText = r.Sensor
		}
		name, help, idx := legacyMetricMeta(r.Category, descText)
		emitOne(name, help, idx, r.Key, r.Value)
	}

	if len(tbVals) > 0 {
		batIdxVals := make(map[int]float64, 10)
		for d := range 10 {
			if val, ok := tbVals[d]; ok {
				batIdxVals[d+1] = val
			}
		}
		if val, ok := tbVals[1]; ok {
			batIdxVals[1] = val
		}
		if val, ok := tbVals[2]; ok {
			batIdxVals[2] = val
		}
		for idx := 1; idx <= 10; idx++ {
			if val, ok := batIdxVals[idx]; ok {
				name, help, idxStr := legacyMetricMeta(model.CategoryTemperature, fmt.Sprintf("Battery %d", idx))
				emitOne(name, help, idxStr, fmt.Sprintf("TB%dT", idx-1), val)
			}
		}
	}

	// Fans: match real v1.1.1 exposition (1-based index, independent fan count, valid fields only).
	if snap.HasFanCount {
		emitOne("sensor_fans_fan_count", "Fans Fan Count", "", "", float64(snap.FanCount))
	} else if len(snap.Fans) > 0 {
		emitOne("sensor_fans_fan_count", "Fans Fan Count", "", "", float64(len(snap.Fans)))
	}
	for _, f := range snap.Fans {
		idx := strconv.Itoa(f.Index)
		if f.HasCurrent {
			emitOne("sensor_fan_current_speed_rpm", "Fan Current Speed", idx, "", f.CurrentRPM)
		}
		if f.HasMin {
			emitOne("sensor_fan_minimal_speed_rpm", "Fan Minimal Speed", idx, "", f.MinRPM)
		}
		if f.HasMax {
			emitOne("sensor_fan_maximum_speed_rpm", "Fan Maximum Speed", idx, "", f.MaxRPM)
		}
		if f.HasTarget {
			emitOne("sensor_fan_target_speed_rpm", "Fan Target Speed", idx, "", f.TargetRPM)
		}
	}

	// Battery: emit only directly measured AppleSmartBattery metrics when a real battery
	// is present. Unverified v1 SMC BNum/BSIn/BATP bitfields are omitted rather than fabricated.
	if snap.Battery.Present {
		b := snap.Battery
		if b.HasPower {
			emitOne("sensor_battery_power_watt", "Battery Power", "", "", b.PowerWatts)
		}
		if b.HasTemperature {
			emitOne("sensor_battery_battery_temperature_celsius", "Battery Battery Temperature", "", "", b.TemperatureCelsius)
		}
		if b.HasChargeRatio {
			emitOne("sensor_battery_battery_charge", "Battery Battery Charge", "", "", b.ChargeRatio*100.0)
		}
		if b.HasCycleCount {
			emitOne("sensor_battery_battery_cycles", "Battery Battery Cycles", "", "", float64(b.CycleCount))
		}
		if b.HasHealthRatio {
			emitOne("sensor_battery_battery_health", "Battery Battery Health", "", "", b.HealthRatio*100.0)
		}
	}

	return emittedCount
}

func legacyMetricMeta(cat model.Category, description string) (name, help, index string) {
	catLabel := legacyCategoryLabel(cat)
	unitSuffix := legacyUnitSuffix(cat)

	rawHelp := catLabel + " " + description
	idxMatches := legacyDigitRe.FindAllStringIndex(description, -1)
	if len(idxMatches) == 1 && idxMatches[0][0] > 0 {
		index = description[idxMatches[0][0]:idxMatches[0][1]]
		rawHelp = description[:idxMatches[0][0]] + description[idxMatches[0][1]:]
	}

	rawHelp = strings.TrimSpace(strings.ReplaceAll(rawHelp, "  ", " "))
	fq := sanitizeLegacyToken(rawHelp)
	if fq == "" {
		fq = "unknown"
	}
	name = "sensor_" + fq + unitSuffix
	// Derive deterministic canonical HELP from normalized fq so case differences
	// across sibling keys (e.g. "GPU Tg0C" vs "GPU Tg1c") never conflict.
	help = "Legacy sensor " + strings.ReplaceAll(fq, "_", " ")
	return name, help, index
}

func sanitizeLegacyToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	prevUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func sanitizeLegacyMetricName(name string) string {
	tok := sanitizeLegacyToken(name)
	if tok == "" {
		return "sensor_unknown"
	}
	if tok[0] >= '0' && tok[0] <= '9' {
		return "sensor_" + tok
	}
	return tok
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
