package smc

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
)

// FixedPointSpec defines signedness and divisor for AppleSMC fixed-point types.
type FixedPointSpec struct {
	Divisor float64
	Signed  bool
}

// fixedPointTypes maps AppleSMC 16-bit fixed-point fourCC types (big-endian).
var fixedPointTypes = map[string]FixedPointSpec{
	"fp1f": {Divisor: 32768.0},
	"fp2e": {Divisor: 16384.0},
	"fp3d": {Divisor: 8192.0},
	"fp4c": {Divisor: 4096.0},
	"fp5b": {Divisor: 2048.0},
	"fp6a": {Divisor: 1024.0},
	"fp79": {Divisor: 512.0},
	"fp88": {Divisor: 256.0},
	"fpa6": {Divisor: 64.0},
	"fpc4": {Divisor: 16.0},
	"fpe2": {Divisor: 4.0},
	"sp1e": {Divisor: 16384.0, Signed: true},
	"sp2d": {Divisor: 8192.0, Signed: true},
	"sp3c": {Divisor: 4096.0, Signed: true},
	"sp4b": {Divisor: 2048.0, Signed: true},
	"sp5a": {Divisor: 1024.0, Signed: true},
	"sp69": {Divisor: 512.0, Signed: true},
	"sp78": {Divisor: 256.0, Signed: true},
	"sp87": {Divisor: 128.0, Signed: true},
	"sp96": {Divisor: 64.0, Signed: true},
	"spa5": {Divisor: 32.0, Signed: true},
	"spb4": {Divisor: 16.0, Signed: true},
	"spf0": {Divisor: 1.0, Signed: true},
}

// IsNumericType reports whether an AppleSMC data type represents a scalar numeric sensor.
func IsNumericType(dataType string) bool {
	t := NormalizeType(dataType)
	switch t {
	case "flt", "ioft", "ui8", "ui16", "ui32", "si8", "si16", "si32":
		return true
	default:
		_, ok := fixedPointTypes[t]
		return ok
	}
}

// ExpectedScalarWidth returns the exact required byte width for supported AppleSMC scalar
// numeric and flag types, or (0, false) for non-scalar/unsupported types.
func ExpectedScalarWidth(dataType string) (uint32, bool) {
	t := NormalizeType(dataType)
	switch t {
	case "ui8", "si8", "flag":
		return 1, true
	case "ui16", "si16":
		return 2, true
	case "flt", "ui32", "si32":
		return 4, true
	case "ioft":
		return 8, true
	default:
		if _, ok := fixedPointTypes[t]; ok {
			return 2, true
		}
		return 0, false
	}
}

// NormalizeType strips trailing null and space padding from a 4-byte SMC type code.
func NormalizeType(dataType string) string {
	return strings.TrimRight(dataType, "\x00 ")
}

// SafeKeyLabel encodes a 4-byte SMC key into a reversible, guaranteed printable ASCII string.
// Printable ASCII keys (0x20..0x7E) are returned unchanged; any key containing non-printable or
// non-ASCII bytes is encoded as "0x<8-hex>" so Prometheus label validation can never fail.
func SafeKeyLabel(rawKey string) string {
	for i := range len(rawKey) {
		b := rawKey[i]
		if b < 0x20 || b > 0x7E {
			return "0x" + hex.EncodeToString([]byte(rawKey))
		}
	}
	return rawKey
}

// DecodeFloat64 safely decodes raw AppleSMC bytes into float64 with exact scalar width checks.
// Both short and oversized payloads are rejected so misaligned SMC keys never produce garbage.
func DecodeFloat64(dataType string, raw []byte) (float64, error) {
	t := NormalizeType(dataType)
	if len(raw) == 0 {
		return 0, fmt.Errorf("empty payload for type %q", t)
	}

	switch t {
	case "flt":
		if len(raw) != 4 {
			return 0, fmt.Errorf("invalid flt payload size: got %d bytes, want 4", len(raw))
		}
		v := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw)))
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("non-finite flt value")
		}
		return v, nil

	case "ioft":
		// Apple Silicon ioft is a signed 48.16 fixed-point integer in little-endian.
		if len(raw) != 8 {
			return 0, fmt.Errorf("invalid ioft payload size: got %d bytes, want 8", len(raw))
		}
		signed := int64(binary.LittleEndian.Uint64(raw))
		return float64(signed) / 65536.0, nil

	case "ui8":
		if len(raw) != 1 {
			return 0, fmt.Errorf("invalid ui8 payload size: got %d bytes, want 1", len(raw))
		}
		return float64(raw[0]), nil
	case "ui16":
		if len(raw) != 2 {
			return 0, fmt.Errorf("invalid ui16 payload size: got %d bytes, want 2", len(raw))
		}
		return float64(binary.BigEndian.Uint16(raw)), nil
	case "ui32":
		if len(raw) != 4 {
			return 0, fmt.Errorf("invalid ui32 payload size: got %d bytes, want 4", len(raw))
		}
		return float64(binary.BigEndian.Uint32(raw)), nil

	case "si8":
		if len(raw) != 1 {
			return 0, fmt.Errorf("invalid si8 payload size: got %d bytes, want 1", len(raw))
		}
		return float64(int8(raw[0])), nil
	case "si16":
		if len(raw) != 2 {
			return 0, fmt.Errorf("invalid si16 payload size: got %d bytes, want 2", len(raw))
		}
		return float64(int16(binary.BigEndian.Uint16(raw))), nil
	case "si32":
		if len(raw) != 4 {
			return 0, fmt.Errorf("invalid si32 payload size: got %d bytes, want 4", len(raw))
		}
		return float64(int32(binary.BigEndian.Uint32(raw))), nil

	default:
		spec, ok := fixedPointTypes[t]
		if !ok {
			return 0, fmt.Errorf("unsupported numeric SMC type %q", t)
		}
		if len(raw) != 2 {
			return 0, fmt.Errorf("invalid %s payload size: got %d bytes, want 2", t, len(raw))
		}
		u := binary.BigEndian.Uint16(raw)
		if spec.Signed {
			return float64(int16(u)) / spec.Divisor, nil
		}
		return float64(u) / spec.Divisor, nil
	}
}

// DecodeUint32 safely decodes unsigned integer SMC payloads (ui8/ui16/ui32/flag) with exact width checks.
func DecodeUint32(dataType string, raw []byte) (uint32, error) {
	t := NormalizeType(dataType)
	if len(raw) == 0 {
		return 0, fmt.Errorf("empty payload for uint32 type %q", t)
	}
	switch t {
	case "ui8", "flag":
		if len(raw) != 1 {
			return 0, fmt.Errorf("invalid %s payload size: got %d bytes, want 1", t, len(raw))
		}
		return uint32(raw[0]), nil
	case "ui16":
		if len(raw) != 2 {
			return 0, fmt.Errorf("invalid ui16 payload size: got %d bytes, want 2", len(raw))
		}
		return uint32(binary.BigEndian.Uint16(raw)), nil
	case "ui32":
		if len(raw) != 4 {
			return 0, fmt.Errorf("invalid ui32 payload size: got %d bytes, want 4", len(raw))
		}
		return binary.BigEndian.Uint32(raw), nil
	default:
		return 0, fmt.Errorf("unsupported uint32 SMC type %q", t)
	}
}
