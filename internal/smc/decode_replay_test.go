package smc

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/xykong/macos-sensor-exporter/internal/model"
	"github.com/xykong/macos-sensor-exporter/internal/platform"
)

func TestDecodeFloat64ValidAndSignedTypes(t *testing.T) {
	fltBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(fltBuf, math.Float32bits(46.5))

	ioftNeg := make([]byte, 8)
	vNeg := int64(-12.5 * 65536)
	binary.LittleEndian.PutUint64(ioftNeg, uint64(vNeg))

	sp78Neg := make([]byte, 2)
	sNeg := int16(-5.25 * 256)
	binary.BigEndian.PutUint16(sp78Neg, uint16(sNeg))

	fpe2Buf := make([]byte, 2)
	binary.BigEndian.PutUint16(fpe2Buf, 1200*4)

	tests := []struct {
		name     string
		dataType string
		raw      []byte
		want     float64
	}{
		{"flt positive", "flt ", fltBuf, 46.5},
		{"ioft signed negative", "ioft", ioftNeg, -12.5},
		{"sp78 signed negative", "sp78", sp78Neg, -5.25},
		{"fpe2 fan rpm", "fpe2", fpe2Buf, 1200.0},
		{"ui8", "ui8 ", []byte{42}, 42.0},
		{"si8 negative", "si8 ", []byte{0xFE}, -2.0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeFloat64(tc.dataType, tc.raw)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if math.Abs(got-tc.want) > 1e-4 {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDecodeFloat64AndUint32RejectShortAndOversizedPayloads(t *testing.T) {
	badFloatCases := []struct {
		dataType string
		raw      []byte
	}{
		{"flt", nil},
		{"flt", []byte{1, 2, 3}},
		{"flt", []byte{1, 2, 3, 4, 5}},
		{"ioft", []byte{1, 2, 3, 4, 5, 6, 7}},
		{"ioft", []byte{1, 2, 3, 4, 5, 6, 7, 8, 9}},
		{"sp78", []byte{0x10}},
		{"sp78", []byte{0x10, 0x00, 0x00}},
		{"fpe2", []byte{}},
		{"ui8", []byte{1, 2}},
		{"si8", []byte{1, 2}},
		{"ui16", []byte{0x01}},
		{"ui16", []byte{0x01, 0x02, 0x03}},
		{"ui32", []byte{0x01, 0x02}},
		{"ui32", []byte{0x01, 0x02, 0x03, 0x04, 0x05}},
		{"ch8*", []byte("abcd")},
	}
	for _, tc := range badFloatCases {
		if _, err := DecodeFloat64(tc.dataType, tc.raw); err == nil {
			t.Errorf("DecodeFloat64(%q, len=%d) expected error, got nil", tc.dataType, len(tc.raw))
		}
	}

	badUintCases := []struct {
		dataType string
		raw      []byte
	}{
		{"ui8", []byte{}},
		{"ui8", []byte{1, 2}},
		{"flag", []byte{0, 1}},
		{"ui16", []byte{1}},
		{"ui16", []byte{1, 2, 3}},
		{"ui32", []byte{1, 2, 3}},
		{"ui32", []byte{1, 2, 3, 4, 5}},
	}
	for _, tc := range badUintCases {
		if _, err := DecodeUint32(tc.dataType, tc.raw); err == nil {
			t.Errorf("DecodeUint32(%q, len=%d) expected error, got nil", tc.dataType, len(tc.raw))
		}
	}
}

func TestSafeKeyLabelEncodesNonPrintableReversibly(t *testing.T) {
	if got := SafeKeyLabel("Tp1i"); got != "Tp1i" {
		t.Fatalf("expected printable ASCII preserved, got %q", got)
	}
	raw := string([]byte{0x54, 0xFF, 0x00, 0x41})
	got := SafeKeyLabel(raw)
	if got != "0x54ff0041" {
		t.Fatalf("expected reversible hex encoding 0x54ff0041, got %q", got)
	}
}

// TestGoldenReplayIntelPreventsCorruptTemp reproduces the real HE-MacPro (Intel Xeon)
// bug where v1.x emitted 59,701 °C under cpu_efficiency_core and verifies strict Intel rules.
func TestGoldenReplayIntelPreventsCorruptTemp(t *testing.T) {
	fam := platform.DetectFamily("Intel(R) Xeon(R) W-3245 CPU @ 3.20GHz", "amd64")
	if fam != platform.FamilyIntel {
		t.Fatalf("expected intel family, got %s", fam)
	}

	if _, ok := ClassifyKey(KeyMeta{Key: "Te0S", DataType: "ioft", DataSize: 8}, fam, false); ok {
		t.Fatalf("Intel temperature classifier must reject ioft payload")
	}

	spec, ok := ClassifyKey(KeyMeta{Key: "Te0T", DataType: "sp78", DataSize: 2}, fam, false)
	if !ok || spec.Group != "pcie" {
		t.Fatalf("expected Te0T on Intel to map to pcie, got ok=%v group=%s", ok, spec.Group)
	}

	if _, ok := ClassifyKey(KeyMeta{Key: "TCzC", DataType: "sp78", DataSize: 2}, fam, false); ok {
		t.Errorf("TCzC must not match Intel per-core rule")
	}
	if _, ok := ClassifyKey(KeyMeta{Key: "TezT", DataType: "sp78", DataSize: 2}, fam, false); ok {
		t.Errorf("TezT must not match Intel PCIe rule")
	}
	if spec, ok := ClassifyKey(KeyMeta{Key: "TCaC", DataType: "sp78", DataSize: 2}, fam, false); !ok || spec.Group != "cpu" {
		t.Errorf("TCaC hex core index should match cpu, got ok=%v group=%s", ok, spec.Group)
	}

	for _, bad := range []float64{59701.0, 59755.0, 4.0, -127.0, 128.0, math.NaN(), math.Inf(1)} {
		if ok, _ := model.ValidateReading(model.CategoryTemperature, bad); ok {
			t.Errorf("ValidateReading(temperature, %v) should reject corrupt value", bad)
		}
	}
	// Genuine 40.0 C reading must ALWAYS pass validation (R16: never heuristically dropped).
	if ok, reason := model.ValidateReading(model.CategoryTemperature, 40.0); !ok {
		t.Fatalf("40.0 C must pass plausibility validation, got rejected (%s)", reason)
	}
}

func TestGoldenReplayAppleSiliconM4M5AndV1Aliases(t *testing.T) {
	for _, tc := range []struct {
		brand string
		want  platform.Family
	}{
		{"Apple M4 Max", platform.FamilyM4},
		{"Apple M5 Max", platform.FamilyM5},
		{"Apple M6 Pro", platform.FamilyM6},
	} {
		if got := platform.DetectFamily(tc.brand, "arm64"); got != tc.want {
			t.Errorf("DetectFamily(%q) = %s, want %s", tc.brand, got, tc.want)
		}
	}

	tpSpec, ok := ClassifyKey(KeyMeta{Key: "Tp1i", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	if !ok || tpSpec.Group != "cpu" || tpSpec.Sensor != "cpu_tp_tp1i" {
		t.Fatalf("unexpected M5 Tp1i spec: ok=%v spec=%+v", ok, tpSpec)
	}
	teSpec, ok := ClassifyKey(KeyMeta{Key: "Te0S", DataType: "flt", DataSize: 4}, platform.FamilyM4, false)
	if !ok || teSpec.Group != "cpu" || teSpec.Sensor != "cpu_te_te0s" {
		t.Fatalf("unexpected M4 Te0S spec: ok=%v spec=%+v", ok, teSpec)
	}

	// Verified v1.1.1 legacy aliases (R04).
	ambSpec, ok := ClassifyKey(KeyMeta{Key: "TaLP", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	if !ok || ambSpec.Group != "ambient" || ambSpec.LegacyID != "Airflow Left" {
		t.Fatalf("expected TaLP -> ambient / Airflow Left, got ok=%v spec=%+v", ok, ambSpec)
	}
	ibSpec, ok := ClassifyKey(KeyMeta{Key: "IB0R", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	if !ok || ibSpec.LegacyID != "Battery Rail" {
		t.Fatalf("expected IB0R -> Battery Rail, got ok=%v spec=%+v", ok, ibSpec)
	}
	tb0, _ := ClassifyKey(KeyMeta{Key: "TB0T", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	tb1, _ := ClassifyKey(KeyMeta{Key: "TB1T", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	tb2, _ := ClassifyKey(KeyMeta{Key: "TB2T", DataType: "flt", DataSize: 4}, platform.FamilyM5, false)
	if tb0.LegacyID != "Battery" || tb1.LegacyID != "Battery 1" || tb2.LegacyID != "Battery 2" {
		t.Fatalf("R04 TB* legacy IDs mismatch: TB0T=%q TB1T=%q TB2T=%q", tb0.LegacyID, tb1.LegacyID, tb2.LegacyID)
	}
	// Intel default classification must also include TB0T..TB9T (R04).
	for _, k := range []string{"TB0T", "TB1T", "TB3T", "TB9T"} {
		spec, ok := ClassifyKey(KeyMeta{Key: k, DataType: "sp78", DataSize: 2}, platform.FamilyIntel, false)
		if !ok || spec.Group != "battery" || spec.Category != model.CategoryTemperature {
			t.Fatalf("R04 violation: Intel default catalog missed %s: ok=%v spec=%+v", k, ok, spec)
		}
	}

	if ok, reason := model.ValidateReading(model.CategoryFan, 0.0); !ok {
		t.Fatalf("fan 0 RPM must be accepted, got rejected (%s)", reason)
	}
}

// TestSMCPartialDiscoveryRetainsRichestAndSchedulesRetry verifies R02:
// fan-only discovery, 1-survivor partial scan with transport errors, and degraded refresh
// never permanently lock out SMC sensors or shrink a better last-good inventory.
func TestSMCPartialDiscoveryRetainsRichestAndSchedulesRetry(t *testing.T) {
	col := NewCollector(false)
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// 1. Fan-only partial discovery (0 temperature entries): must NOT mark complete, schedules retry.
	fansOnly := map[string]KeyMeta{"FNum": {Key: "FNum", DataType: "ui8", DataSize: 1}}
	if err := col.applyDiscoveryResultLocked(nil, fansOnly, false, 3, 0, nil, t0); err != nil {
		t.Fatalf("fan-only partial discovery should succeed temporarily: %v", err)
	}
	if col.discoveryComplete {
		t.Fatalf("R02 violation: fan-only partial discovery must NOT mark discoveryComplete=true")
	}
	if !col.shouldRunDiscoveryLocked(t0.Add(20 * time.Second)) {
		t.Fatalf("incomplete discovery must retry after backoff window")
	}

	// 1b. R02d: Split-batch fan discovery — batch 1 had FNum only, batch 2 finds F0Ac only (with index error):
	// MUST merge F0Ac into existing FNum inventory instead of dropping it!
	if err := col.applyDiscoveryResultLocked(nil, map[string]KeyMeta{"F0Ac": {Key: "F0Ac", DataType: "fpe2", DataSize: 2}}, false, 1, 0, nil, t0.Add(20*time.Second)); err != nil {
		t.Fatalf("R02d violation: split-batch fan sub-key merge with existing FNum failed: %v", err)
	}
	if _, hasF0Ac := col.fanMetas["F0Ac"]; !hasF0Ac {
		t.Fatalf("R02d violation: split-batch discovery dropped F0Ac even though FNum already existed")
	}
	if _, hasFNum := col.fanMetas["FNum"]; !hasFNum {
		t.Fatalf("R02d violation: split-batch discovery lost prior FNum")
	}
	if col.discoveryComplete {
		t.Fatalf("R02d violation: split-batch incomplete fan discovery must stay discoveryComplete=false")
	}

	// 2. Complete full discovery with 3 entries + FNum -> marks complete.
	fullEntries := []discoveredEntry{
		{meta: KeyMeta{Key: "Tp01", DataType: "flt", DataSize: 4}},
		{meta: KeyMeta{Key: "Tp02", DataType: "flt", DataSize: 4}},
		{meta: KeyMeta{Key: "Tg0C", DataType: "flt", DataSize: 4}},
	}
	if err := col.applyDiscoveryResultLocked(fullEntries, fansOnly, false, 0, 0, nil, t0.Add(20*time.Second)); err != nil {
		t.Fatalf("full discovery failed: %v", err)
	}
	if !col.discoveryComplete || len(col.entries) != 3 {
		t.Fatalf("expected complete inventory of 3 entries, got complete=%v len=%d", col.discoveryComplete, len(col.entries))
	}

	// 3. Degraded partial refresh with DIFFERENT equal-size partial subset (Tp03 instead of Tp02)
	// MUST union-merge by key identity so Tp02 is NEVER lost (R02)!
	partialDifferent := []discoveredEntry{
		{meta: KeyMeta{Key: "Tp01", DataType: "flt", DataSize: 4}},
		{meta: KeyMeta{Key: "Tp03", DataType: "flt", DataSize: 4}},
		{meta: KeyMeta{Key: "Tg0C", DataType: "flt", DataSize: 4}},
	}
	if err := col.applyDiscoveryResultLocked(partialDifferent, map[string]KeyMeta{}, false, 1, 0, nil, t0.Add(time.Hour)); err != nil {
		t.Fatalf("degraded refresh error: %v", err)
	}
	if len(col.entries) != 4 {
		t.Fatalf("R02 violation: partial refresh should union-preserve Tp02 alongside Tp03 (want 4 entries, got %d)", len(col.entries))
	}
	if _, ok := col.fanMetas["FNum"]; !ok {
		t.Fatalf("R02 violation: partial refresh lost FNum from prior good fan inventory")
	}
	if col.discoveryComplete {
		t.Fatalf("degraded refresh must clear discoveryComplete so recovery retries")
	}

	// 4. Truncated scan MUST NOT be treated as complete (R02).
	if err := col.applyDiscoveryResultLocked(partialDifferent, fansOnly, true, 0, 0, nil, t0.Add(2*time.Hour)); err != nil {
		t.Fatalf("truncated scan error: %v", err)
	}
	if col.discoveryComplete {
		t.Fatalf("R02 violation: truncated scan must not set discoveryComplete=true")
	}

	// 5. Empty inventory OR fan-subkey-only (F0Ac without FNum) MUST honor backoff AND return error (R02a).
	emptyCol := NewCollector(false)
	if err := emptyCol.applyDiscoveryResultLocked(nil, map[string]KeyMeta{"F0Ac": {Key: "F0Ac", DataType: "fpe2", DataSize: 2}}, false, 1, 0, nil, t0); err == nil {
		t.Fatalf("R02a violation: fan-subkey-only discovery without FNum must return error")
	}
	if emptyCol.shouldRunDiscoveryLocked(t0.Add(5 * time.Second)) {
		t.Fatalf("R02 violation: empty inventory bypassed scheduled backoff")
	}
	if err := emptyCol.ensureDiscovered(context.Background(), 0, platform.FamilyM5, t0.Add(5*time.Second)); err == nil {
		t.Fatalf("R02a violation: fan-subkey-only inventory during backoff returned nil instead of error")
	}
	if !emptyCol.shouldRunDiscoveryLocked(t0.Add(20 * time.Second)) {
		t.Fatalf("empty inventory should retry once backoff elapses")
	}

	// 6. R02b & R02e: Abnormal SMC metadata status (0x85), zero/oversized width, scalar width mismatch
	// (flt with size 1 or 33), or known key switching to inapplicable scalar type (flag/1 or ui16/2)
	// schedules short retry and sets skipRead so mismatched bytes are never decoded under old type.
	if ok, mErr := classifyMetaReply(true, 0x84, "", 0, false); ok || mErr {
		t.Fatalf("unknown key 0x84 should be normal absence: ok=%v mErr=%v", ok, mErr)
	}
	if ok, mErr := classifyMetaReply(true, 0, "ch8*", 8, false); ok || mErr {
		t.Fatalf("unknown non-scalar ch8* key should be ignored without metaErr: ok=%v mErr=%v", ok, mErr)
	}
	if ok, mErr := classifyMetaReply(true, 0, "ch8*", 8, true); ok || !mErr {
		t.Fatalf("known key changing to non-scalar ch8* must be metaErr=true: ok=%v mErr=%v", ok, mErr)
	}
	// R02h: Explicit metaStatus separation between transient transport/SMC failures
	// (metaTransportErr) and successful replies carrying incompatible/non-scalar types
	// or invalid widths (metaTypeMismatch).
	if st := classifyMetaStatus(false, 0, "sp78", 2, true); st != metaTransportErr {
		t.Fatalf("R02h: !krOK must be metaTransportErr, got %v", st)
	}
	if st := classifyMetaStatus(true, 0x85, "sp78", 2, true); st != metaTransportErr {
		t.Fatalf("R02h: smcRes=0x85 must be metaTransportErr, got %v", st)
	}
	if st := classifyMetaStatus(true, 0x84, "", 0, true); st != metaTransportErr {
		t.Fatalf("R02h: known key 0x84 must be metaTransportErr, got %v", st)
	}
	if st := classifyMetaStatus(true, 0, "ch8*", 1, true); st != metaTypeMismatch {
		t.Fatalf("R02h: known key switching to ch8*/1 must be metaTypeMismatch, got %v", st)
	}
	if st := classifyMetaStatus(true, 0, "ch8*", 2, true); st != metaTypeMismatch {
		t.Fatalf("R02h: known key switching to ch8*/2 must be metaTypeMismatch, got %v", st)
	}
	if st := classifyMetaStatus(true, 0, "ch8*", 8, false); st != metaIgnored {
		t.Fatalf("R02h: unknown ch8*/8 must be metaIgnored, got %v", st)
	}
	if st := classifyMetaStatus(true, 0, "flt", 2, true); st != metaTypeMismatch {
		t.Fatalf("R02h: known key scalar width mismatch flt/2 must be metaTypeMismatch, got %v", st)
	}
	if st := classifyMetaStatus(true, 0, "flt", 0, true); st != metaTypeMismatch {
		t.Fatalf("R02h: known key zero width must be metaTypeMismatch, got %v", st)
	}
	if st := classifyMetaStatus(true, 0, "sp78", 2, true); st != metaOK {
		t.Fatalf("R02h: valid sp78/2 must be metaOK, got %v", st)
	}
	if ok, mErr := classifyMetaReply(true, 0x85, "flt", 4, true); ok || !mErr {
		t.Fatalf("R02b violation: known key status 0x85 must be metaErr=true: ok=%v mErr=%v", ok, mErr)
	}
	if ok, mErr := classifyMetaReply(true, 0, "flt", 0, true); ok || !mErr {
		t.Fatalf("R02b violation: known key zero dataSize must be metaErr=true: ok=%v mErr=%v", ok, mErr)
	}
	for _, badSize := range []uint32{1, 2, 8, 33} {
		if ok, mErr := classifyMetaReply(true, 0, "flt", badSize, true); ok || !mErr {
			t.Fatalf("R02b violation: flt with invalid width %d must be metaErr=true: ok=%v mErr=%v", badSize, ok, mErr)
		}
		if ok, mErr := classifyMetaReply(true, 0, "flt", badSize, false); ok || !mErr {
			t.Fatalf("R02b violation: unknown flt with invalid width %d must be metaErr=true: ok=%v mErr=%v", badSize, ok, mErr)
		}
	}
	if ok, mErr := classifyMetaReply(true, 0, "flt", 4, true); !ok || mErr {
		t.Fatalf("valid flt width 4 failed: ok=%v mErr=%v", ok, mErr)
	}

	colTB := NewCollector(false)
	initWithTB := []discoveredEntry{
		{meta: KeyMeta{Key: "TB1T", DataType: "flt", DataSize: 4}},
		{meta: KeyMeta{Key: "Tp01", DataType: "flt", DataSize: 4}},
	}
	if err := colTB.applyDiscoveryResultLocked(initWithTB, fansOnly, false, 0, 0, nil, t0); err != nil || !colTB.discoveryComplete {
		t.Fatalf("initial TB1T discovery failed: err=%v complete=%v", err, colTB.discoveryComplete)
	}
	// Refresh where TB1T switched to inapplicable type (flag/1 or ui16/2 -> metaErrors=1 + typeMismatchKeys["TB1T"]):
	// TB1T identity MUST stay tracked with skipRead=true, discoveryComplete=false (15s retry, NOT 30m)!
	mismatch := map[string]struct{}{"TB1T": {}}
	if err := colTB.applyDiscoveryResultLocked(initWithTB[1:], fansOnly, false, 0, 1, mismatch, t0.Add(time.Hour)); err != nil {
		t.Fatalf("meta-error refresh returned unexpected error: %v", err)
	}
	if colTB.discoveryComplete || len(colTB.entries) != 2 {
		t.Fatalf("R02b/R02e violation: known TB1T lost or marked complete on metaErrors=1: complete=%v len=%d", colTB.discoveryComplete, len(colTB.entries))
	}
	for _, e := range colTB.entries {
		if e.meta.Key == "TB1T" && !e.skipRead {
			t.Fatalf("R02e violation: mismatched known TB1T must set skipRead=true until re-verified")
		}
		if e.meta.Key == "Tp01" && e.skipRead {
			t.Fatalf("healthy Tp01 should not have skipRead=true")
		}
	}
	// Next short retry sees TB1T back as flt/4 -> skipRead clears and discoveryComplete recovers!
	if err := colTB.applyDiscoveryResultLocked(initWithTB, fansOnly, false, 0, 0, nil, t0.Add(time.Hour+20*time.Second)); err != nil {
		t.Fatalf("recovery discovery failed: %v", err)
	}
	if !colTB.discoveryComplete {
		t.Fatalf("expected discoveryComplete=true after TB1T recovered")
	}
	for _, e := range colTB.entries {
		if e.skipRead {
			t.Fatalf("expected skipRead=false after TB1T recovered, got true for %s", e.meta.Key)
		}
	}

	// 6b. P3 R02e: Single-key inventory (ONLY TB1T sp78/2, 0 other keys, no FNum) switches to ui16/2:
	// MUST quarantine TB1T BEFORE early return, fail on refresh AND during backoff, then recover cleanly!
	colSole := NewCollector(false)
	soleTB := []discoveredEntry{{meta: KeyMeta{Key: "TB1T", DataType: "sp78", DataSize: 2}}}
	if err := colSole.applyDiscoveryResultLocked(soleTB, nil, false, 0, 0, nil, t0); err != nil {
		t.Fatalf("sole TB1T init failed: %v", err)
	}
	if err := colSole.applyDiscoveryResultLocked(nil, nil, false, 0, 1, map[string]struct{}{"TB1T": {}}, t0.Add(time.Hour)); err == nil {
		t.Fatalf("R02e violation: quarantining sole key TB1T must return unavailable error")
	}
	if colSole.hasUsableInventoryLocked() || !colSole.entries[0].skipRead {
		t.Fatalf("R02e violation: sole key TB1T must have skipRead=true and unusable inventory")
	}
	if err := colSole.ensureDiscovered(context.Background(), 0, platform.FamilyM5, t0.Add(time.Hour+5*time.Second)); err == nil {
		t.Fatalf("R02e violation: quarantined sole key must continue failing during 15s backoff")
	}
	if err := colSole.applyDiscoveryResultLocked(soleTB, nil, false, 0, 0, nil, t0.Add(time.Hour+20*time.Second)); err != nil || !colSole.hasUsableInventoryLocked() || colSole.entries[0].skipRead {
		t.Fatalf("R02e violation: sole key TB1T failed to recover after valid type returned: err=%v", err)
	}

	// 6c. P2 R02f: Fan key type mismatch (FNum ui8/1 switches to si8/1):
	// MUST quarantine FNum in skippedFanKeys so collectFans NEVER decodes 0xFF as 255 fans,
	// fail when no other usable sensors exist (including during backoff), and recover when ui8/1 returns!
	if isValidFanKeyType("FNum", "si8") {
		t.Fatalf("R02f violation: FNum with si8 must be rejected by isValidFanKeyType")
	}
	colFanMis := NewCollector(false)
	fansInit := map[string]KeyMeta{
		"FNum": {Key: "FNum", DataType: "ui8", DataSize: 1},
		"F0Ac": {Key: "F0Ac", DataType: "fpe2", DataSize: 2},
	}
	if err := colFanMis.applyDiscoveryResultLocked(nil, fansInit, false, 1, 0, nil, t0); err != nil {
		t.Fatalf("fan init failed: %v", err)
	}
	// Refresh where F0Ac is fine but FNum switched to si8 -> typeMismatchKeys["FNum"]:
	if err := colFanMis.applyDiscoveryResultLocked(nil, map[string]KeyMeta{"F0Ac": fansInit["F0Ac"]}, false, 0, 1, map[string]struct{}{"FNum": {}}, t0.Add(20*time.Second)); err == nil {
		t.Fatalf("R02f violation: quarantined FNum with no sensor entries must return error")
	}
	if colFanMis.isFanKeyUsableLocked("FNum") || colFanMis.hasUsableInventoryLocked() {
		t.Fatalf("R02f violation: FNum must be quarantined (not usable) after type mismatch")
	}
	if err := colFanMis.ensureDiscovered(context.Background(), 0, platform.FamilyM5, t0.Add(25*time.Second)); err == nil {
		t.Fatalf("R02f violation: quarantined FNum must continue failing during backoff")
	}
	// Recovery when FNum returns ui8/1 -> exits skippedFanKeys and becomes usable again!
	if err := colFanMis.applyDiscoveryResultLocked(nil, fansInit, false, 1, 0, nil, t0.Add(60*time.Second)); err != nil || !colFanMis.isFanKeyUsableLocked("FNum") {
		t.Fatalf("R02f violation: FNum failed to recover after ui8/1 returned: err=%v usable=%v", err, colFanMis.isFanKeyUsableLocked("FNum"))
	}

	// 6d. P2 R02g: Split-batch fan recovery while FNum is quarantined — when FNum switches to si8
	// AND F0Ac is validly verified as ui16/2 in the same scan, F0Ac's new ui16/2 metadata MUST be
	// persisted before returning the FNum-quarantined error, so a subsequent scan that recovers
	// FNum while F0Ac index fails uses ui16/2 (4096 RPM) instead of stale fpe2/2 (1024 RPM)!
	colSplit := NewCollector(false)
	if err := colSplit.applyDiscoveryResultLocked(nil, map[string]KeyMeta{
		"FNum": {Key: "FNum", DataType: "ui8", DataSize: 1},
		"F0Ac": {Key: "F0Ac", DataType: "fpe2", DataSize: 2},
	}, false, 0, 0, nil, t0); err != nil {
		t.Fatalf("R02g init failed: %v", err)
	}
	// Scan 2: FNum quarantined (si8), F0Ac updated to ui16/2 -> must fail (no usable FNum)
	// YET persist F0Ac=ui16/2 in fanMetas!
	if err := colSplit.applyDiscoveryResultLocked(nil, map[string]KeyMeta{
		"F0Ac": {Key: "F0Ac", DataType: "ui16", DataSize: 2},
	}, false, 0, 1, map[string]struct{}{"FNum": {}}, t0.Add(20*time.Second)); err == nil {
		t.Fatalf("R02g: scan with quarantined sole FNum must return error")
	}
	if colSplit.hasUsableInventoryLocked() || colSplit.isFanKeyUsableLocked("FNum") {
		t.Fatalf("R02g: inventory must remain unusable while FNum is quarantined")
	}
	if got := colSplit.fanMetas["F0Ac"].DataType; got != "ui16" {
		t.Fatalf("R02g violation: verified F0Ac ui16/2 was discarded on FNum quarantine, still %q", got)
	}
	// Scan 3: FNum recovers ui8/1 while F0Ac index fails -> F0Ac must still have ui16/2!
	if err := colSplit.applyDiscoveryResultLocked(nil, map[string]KeyMeta{
		"FNum": {Key: "FNum", DataType: "ui8", DataSize: 1},
	}, false, 1, 0, nil, t0.Add(60*time.Second)); err != nil {
		t.Fatalf("R02g split-batch FNum recovery failed: %v", err)
	}
	if !colSplit.isFanKeyUsableLocked("FNum") || !colSplit.isFanKeyUsableLocked("F0Ac") {
		t.Fatalf("R02g: both FNum and F0Ac should be usable after FNum recovery")
	}
	if got := colSplit.fanMetas["F0Ac"].DataType; got != "ui16" {
		t.Fatalf("R02g violation: after split-batch recovery F0Ac DataType=%q, want ui16", got)
	}

	// 7. R02c: Union-merging two disjoint 8192-key truncated scans MUST stay capped at maxDiscoveredSMCKeys,
	// AND fanMetas MUST filter strictly to consumed fan keys (never accumulating thousands of F0xx/F1xx keys).
	colCap := NewCollector(false)
	batchA := make([]discoveredEntry, maxDiscoveredSMCKeys)
	batchB := make([]discoveredEntry, maxDiscoveredSMCKeys)
	fansA := make(map[string]KeyMeta, 500)
	fansB := make(map[string]KeyMeta, 500)
	fansA["FNum"] = KeyMeta{Key: "FNum", DataType: "ui8", DataSize: 1}
	fansA["F0Ac"] = KeyMeta{Key: "F0Ac", DataType: "fpe2", DataSize: 2}
	for i := range 256 {
		kA := fmt.Sprintf("F0%02x", i)
		kB := fmt.Sprintf("F1%02x", i)
		fansA[kA] = KeyMeta{Key: kA, DataType: "ui8", DataSize: 1}
		fansB[kB] = KeyMeta{Key: kB, DataType: "ui8", DataSize: 1}
	}
	for i := range maxDiscoveredSMCKeys {
		batchA[i] = discoveredEntry{meta: KeyMeta{Key: fmt.Sprintf("A%03d", i), DataType: "flt", DataSize: 4}}
		batchB[i] = discoveredEntry{meta: KeyMeta{Key: fmt.Sprintf("B%03d", i), DataType: "flt", DataSize: 4}}
	}
	_ = colCap.applyDiscoveryResultLocked(batchA, fansA, true, 0, 0, nil, t0)
	_ = colCap.applyDiscoveryResultLocked(batchB, fansB, true, 0, 0, nil, t0.Add(20*time.Second))
	if len(colCap.entries) != maxDiscoveredSMCKeys || !colCap.truncated || colCap.discoveryComplete {
		t.Fatalf("R02c violation: merged inventory must stay capped at %d with truncated=true, got len=%d trunc=%v complete=%v",
			maxDiscoveredSMCKeys, len(colCap.entries), colCap.truncated, colCap.discoveryComplete)
	}
	if len(colCap.fanMetas) != 2 {
		t.Fatalf("R02c violation: fanMetas retained unconsumed F0xx/F1xx keys: len=%d (want 2: FNum+F0Ac)", len(colCap.fanMetas))
	}
}

func TestDecodeFanModeDocumentedOnly(t *testing.T) {
	if m, ok := decodeFanMode(0); !ok || m != "auto" {
		t.Fatalf("mode 0 => (%q, %v), want (auto, true)", m, ok)
	}
	if m, ok := decodeFanMode(1); !ok || m != "manual" {
		t.Fatalf("mode 1 => (%q, %v), want (manual, true)", m, ok)
	}
	for _, unknown := range []uint32{2, 3, 255} {
		if m, ok := decodeFanMode(unknown); ok || m != "" {
			t.Errorf("mode %d => (%q, %v), want ('', false)", unknown, m, ok)
		}
	}
}
