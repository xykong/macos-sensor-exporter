package smc

import (
	"encoding/binary"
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

// NormalizeType strips trailing null and space padding from a 4-byte SMC type code.
func NormalizeType(dataType string) string {
	return strings.TrimRight(dataType, "\x00 ")
}

// DecodeFloat64 safely decodes raw AppleSMC bytes into float64 with strict length checks.
// Unlike legacy implementations, signed fixed-point and ioft values preserve valid negative numbers
// and never panic on malformed or truncated payloads.
func DecodeFloat64(dataType string, raw []byte) (float64, error) {
	t := NormalizeType(dataType)
	if len(raw) == 0 {
		return 0, fmt.Errorf("empty payload for type %q", t)
	}

	switch t {
	case "flt":
		if len(raw) < 4 {
			return 0, fmt.Errorf("short flt payload: got %d bytes, want >= 4", len(raw))
		}
		v := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[:4])))
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("non-finite flt value")
		}
		return v, nil

	case "ioft":
		// Apple Silicon ioft is a signed 48.16 fixed-point integer in little-endian.
		if len(raw) < 8 {
			return 0, fmt.Errorf("short ioft payload: got %d bytes, want >= 8", len(raw))
		}
		signed := int64(binary.LittleEndian.Uint64(raw[:8]))
		return float64(signed) / 65536.0, nil

	case "ui8":
		return float64(raw[0]), nil
	case "ui16":
		if len(raw) < 2 {
			return 0, fmt.Errorf("short ui16 payload: got %d bytes", len(raw))
		}
		return float64(binary.BigEndian.Uint16(raw[:2])), nil
	case "ui32":
		if len(raw) < 4 {
			return 0, fmt.Errorf("short ui32 payload: got %d bytes", len(raw))
		}
		return float64(binary.BigEndian.Uint32(raw[:4])), nil

	case "si8":
		return float64(int8(raw[0])), nil
	case "si16":
		if len(raw) < 2 {
			return 0, fmt.Errorf("short si16 payload: got %d bytes", len(raw))
		}
		return float64(int16(binary.BigEndian.Uint16(raw[:2]))), nil
	case "si32":
		if len(raw) < 4 {
			return 0, fmt.Errorf("short si32 payload: got %d bytes", len(raw))
		}
		return float64(int32(binary.BigEndian.Uint32(raw[:4]))), nil

	default:
		spec, ok := fixedPointTypes[t]
		if !ok {
			return 0, fmt.Errorf("unsupported numeric SMC type %q", t)
		}
		if len(raw) < 2 {
			return 0, fmt.Errorf("short %s payload: got %d bytes, want >= 2", t, len(raw))
		}
		u := binary.BigEndian.Uint16(raw[:2])
		if spec.Signed {
			return float64(int16(u)) / spec.Divisor, nil
		}
		return float64(u) / spec.Divisor, nil
	}
}

// DecodeUint32 safely decodes unsigned integer SMC payloads (ui8/ui16/ui32/flag).
func DecodeUint32(dataType string, raw []byte) (uint32, error) {
	t := NormalizeType(dataType)
	if len(raw) == 0 {
		return 0, fmt.Errorf("empty payload for uint32 type %q", t)
	}
	switch t {
	case "ui8", "flag":
		return uint32(raw[0]), nil
	case "ui16":
		if len(raw) < 2 {
			return 0, fmt.Errorf("short ui16 payload: got %d bytes", len(raw))
		}
		return uint32(binary.BigEndian.Uint16(raw[:2])), nil
	case "ui32":
		if len(raw) < 4 {
			return 0, fmt.Errorf("short ui32 payload: got %d bytes", len(raw))
		}
		return binary.BigEndian.Uint32(raw[:4]), nil
	default:
		return 0, fmt.Errorf("unsupported uint32 SMC type %q", t)
	}
}
