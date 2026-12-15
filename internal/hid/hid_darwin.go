//go:build darwin

package hid

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework IOKit
#include "hid_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

const (
	hidInitialRetryBackoff = 30 * time.Second
	hidMaxRetryBackoff     = 5 * time.Minute
)

// rawReading is the Go representation of one structured HID sensor reading,
// decoupling normalization/disambiguation logic from CGO for unit testing.
type rawReading struct {
	category  model.Category
	unit      model.Unit
	serviceID uint64
	name      string
	value     float64
}

type hidNormKey struct {
	cat  model.Category
	norm string
}

type hidProbeResult struct {
	clientOK     bool
	enumOK       bool
	truncated    bool
	serviceCount int
	readingCount int
	records      []rawReading
}

// Collector reads Apple Silicon IOHID sensors via a single short-lived
// IOHIDEventSystemClientRef per scrape. Uses stable IORegistry service IDs
// consistently so alternating sibling visibility never reassigns a label to
// a different physical PMU/sensor.
type Collector struct {
	force   bool
	probeFn func() hidProbeResult
	nowFn   func() time.Time

	mu              sync.Mutex
	intelShortCut   bool
	nextFailRetryAt time.Time
	failBackoff     time.Duration
	lastFailReason  string
	pairOwners      map[hidNormKey]uint64
	collidingKeys   map[hidNormKey]struct{}
}

// NewCollector creates a clean-room IOHID sensor collector.
func NewCollector(force bool) *Collector {
	return &Collector{
		force:         force,
		probeFn:       collectNativeHID,
		nowFn:         time.Now,
		pairOwners:    make(map[hidNormKey]uint64),
		collidingKeys: make(map[hidNormKey]struct{}),
	}
}

func collectNativeHID() hidProbeResult {
	raw := C.mse_hid_collect_all()
	defer C.mse_hid_snapshot_free(&raw)

	res := hidProbeResult{
		clientOK:     raw.client_ok != 0,
		enumOK:       raw.enum_ok != 0,
		truncated:    raw.truncated != 0,
		serviceCount: int(raw.service_count),
		readingCount: int(raw.reading_count),
	}
	if res.readingCount > 0 && raw.readings != nil {
		cSlice := unsafe.Slice(raw.readings, res.readingCount)
		res.records = make([]rawReading, 0, res.readingCount)
		for i := range res.readingCount {
			item := cSlice[i]
			cat, unit, ok := mapHIDCategory(item.category)
			if !ok {
				continue
			}
			res.records = append(res.records, rawReading{
				category:  cat,
				unit:      unit,
				serviceID: uint64(item.service_id),
				name:      strings.TrimSpace(C.GoString(&item.name[0])),
				value:     float64(item.value),
			})
		}
	}
	return res
}

func (c *Collector) Name() string         { return "hid" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) scheduleFailureBackoffLocked(now time.Time, reason string) {
	if c.failBackoff == 0 {
		c.failBackoff = hidInitialRetryBackoff
	} else {
		c.failBackoff *= 2
		if c.failBackoff > hidMaxRetryBackoff {
			c.failBackoff = hidMaxRetryBackoff
		}
	}
	c.nextFailRetryAt = now.Add(c.failBackoff)
	c.lastFailReason = reason
}

func (c *Collector) clearFailureBackoffLocked() {
	c.failBackoff = 0
	c.nextFailRetryAt = time.Time{}
	c.lastFailReason = ""
}

func (c *Collector) Collect(ctx context.Context, snap *model.Snapshot) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	now := time.Now()
	if c.nowFn != nil {
		now = c.nowFn()
	}

	fam := platform.Family(snap.Hardware.Family)
	if !c.force {
		if c.intelShortCut {
			return 0, nil
		}
		if !c.nextFailRetryAt.IsZero() && now.Before(c.nextFailRetryAt) {
			return 0, fmt.Errorf("IOHID sensors unavailable (%s; next retry in %s)",
				c.lastFailReason, c.nextFailRetryAt.Sub(now).Round(time.Second))
		}
	}

	probe := collectNativeHID
	if c.probeFn != nil {
		probe = c.probeFn
	}
	res := probe()

	// Never latch a failed IOHIDEventSystemClientCreate (e.g. during WindowServer restart).
	if !res.clientOK {
		c.scheduleFailureBackoffLocked(now, "IOHIDEventSystemClientCreate failed")
		return 0, fmt.Errorf("IOHIDEventSystemClientCreate failed (WindowServer unavailable)")
	}

	// Never treat an enumeration failure (CopyServices NULL on all matched AND unfiltered queries)
	// as a normal unsupported/empty host, and never latch intelShortCut on enumeration error.
	if !res.enumOK {
		c.scheduleFailureBackoffLocked(now, "IOHIDEventSystemClientCopyServices enumeration failed")
		return 0, fmt.Errorf("IOHIDEventSystemClientCopyServices enumeration failed across all queries")
	}

	if res.truncated {
		snap.HIDTrunc = true
	}

	if res.serviceCount == 0 {
		if fam == platform.FamilyIntel {
			// Enumeration explicitly succeeded on Intel and confirmed 0 Apple Silicon PMU HID services.
			c.clearFailureBackoffLocked()
			if !c.force {
				c.intelShortCut = true
			}
			return 0, nil
		}
		// On Apple Silicon (or unknown family), 0 matched HID services is abnormal: back off
		// probes to avoid hammering WindowServer while continuing to report failure.
		reason := fmt.Sprintf("IOHID enumeration matched 0 sensor services on family %q", string(fam))
		c.scheduleFailureBackoffLocked(now, reason)
		return 0, fmt.Errorf("%s", reason)
	}

	// Services are present; reset any failure backoff.
	c.clearFailureBackoffLocked()

	if res.readingCount <= 0 || len(res.records) == 0 {
		return 0, fmt.Errorf("IOHID matched %d sensor services but returned 0 readable events", res.serviceCount)
	}

	readings, dropped := c.processHIDRecordsLocked(res.records)
	snap.Readings = append(snap.Readings, readings...)
	return dropped, nil
}

func mapHIDCategory(c C.mse_hid_category_t) (model.Category, model.Unit, bool) {
	switch c {
	case C.MSE_HID_CAT_CURRENT:
		return model.CategoryCurrent, model.UnitAmperes, true
	case C.MSE_HID_CAT_VOLTAGE:
		return model.CategoryVoltage, model.UnitVolts, true
	case C.MSE_HID_CAT_TEMP:
		return model.CategoryTemperature, model.UnitCelsius, true
	default:
		return "", "", false
	}
}

// processHIDRecordsLocked validates and normalizes structured HID records.
// Key ALWAYS carries the stable IORegistry service ID when available (independent of
// whether siblings are currently nonzero), and colliding normalized sensor names are
// remembered persistently so two physical PMUs never swap bare labels across scrapes.
func (c *Collector) processHIDRecordsLocked(records []rawReading) ([]model.Reading, uint64) {
	type accepted struct {
		rec  rawReading
		norm string
		idx  int
	}

	var validList []accepted
	var dropped uint64

	for i, r := range records {
		name := strings.TrimSpace(r.name)
		if name == "" {
			name = "noname"
		}
		norm := normalizeHIDName(name)
		if norm == "" {
			norm = "sensor"
		}

		// Record service-ID ownership even for zero readings so alternating siblings
		// are immediately recognized as colliding before they ever share a bare sensor name.
		if r.serviceID != 0 {
			k := hidNormKey{cat: r.category, norm: norm}
			if owner, exists := c.pairOwners[k]; exists && owner != r.serviceID {
				c.collidingKeys[k] = struct{}{}
			} else if !exists {
				c.pairOwners[k] = r.serviceID
			}
		}

		val := r.value
		if r.category == model.CategoryCurrent && val < 0 {
			val = -val
		}
		if val == 0 {
			// Inactive/zero HID channels are normal on macOS; skip without counting as corrupt drops.
			continue
		}
		if ok, _ := model.ValidateReading(r.category, val); !ok {
			dropped++
			continue
		}

		r.name = name
		r.value = val
		validList = append(validList, accepted{rec: r, norm: norm, idx: i})
	}

	// Sort deterministically by (category, norm, serviceID, original index) for stable series ordering.
	sort.Slice(validList, func(i, j int) bool {
		a, b := validList[i], validList[j]
		if a.rec.category != b.rec.category {
			return a.rec.category < b.rec.category
		}
		if a.norm != b.norm {
			return a.norm < b.norm
		}
		if a.rec.serviceID != b.rec.serviceID {
			return a.rec.serviceID < b.rec.serviceID
		}
		return a.idx < b.idx
	})

	out := make([]model.Reading, 0, len(validList))
	usedKey := make(map[string]int, len(validList))

	for _, item := range validList {
		k := hidNormKey{cat: item.rec.category, norm: item.norm}
		_, collides := c.collidingKeys[k]

		sensor := item.norm
		key := item.rec.name
		legacyID := item.rec.name

		if item.rec.serviceID != 0 {
			suffix := fmt.Sprintf("%x", item.rec.serviceID)
			// Key ALWAYS includes stable registry ID so v2 series identity never depends on sibling visibility.
			key = fmt.Sprintf("%s@%s", item.rec.name, suffix)
			if collides {
				sensor = fmt.Sprintf("%s_%s", item.norm, suffix)
				legacyID = fmt.Sprintf("%s %s", item.rec.name, suffix)
			}
		}

		sig := string(item.rec.category) + "|" + sensor + "|" + key
		if n := usedKey[sig]; n > 0 {
			sensor = fmt.Sprintf("%s_%d", sensor, n+1)
			key = fmt.Sprintf("%s#%d", key, n+1)
			legacyID = fmt.Sprintf("%s %d", legacyID, n+1)
		}
		usedKey[sig]++

		out = append(out, model.Reading{
			Category: item.rec.category,
			Source:   "hid",
			Group:    inferHIDGroup(item.rec.name),
			Sensor:   sensor,
			Key:      key,
			Value:    item.rec.value,
			Unit:     item.rec.unit,
			LegacyID: legacyID,
		})
	}

	return out, dropped
}

func normalizeHIDName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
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

func inferHIDGroup(name string) string {
	l := strings.ToLower(name)
	switch {
	case strings.Contains(l, "pmu"):
		return "pmu"
	case strings.Contains(l, "battery") || strings.Contains(l, "gas gauge"):
		return "battery"
	case strings.Contains(l, "nand") || strings.Contains(l, "ssd"):
		return "nand"
	case strings.Contains(l, "gpu"):
		return "gpu"
	case strings.Contains(l, "cpu") || strings.Contains(l, "soc"):
		return "cpu"
	case strings.Contains(l, "airport") || strings.Contains(l, "wifi"):
		return "wireless"
	case strings.Contains(l, "airflow") || strings.Contains(l, "ambient"):
		return "ambient"
	default:
		return "other"
	}
}
