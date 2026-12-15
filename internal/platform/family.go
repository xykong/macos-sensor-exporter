package platform

import "strings"

// Family identifies the broad Mac silicon family for sensor disambiguation.
type Family string

const (
	FamilyIntel        Family = "intel"
	FamilyM1           Family = "m1"
	FamilyM2           Family = "m2"
	FamilyM3           Family = "m3"
	FamilyM4           Family = "m4"
	FamilyM5           Family = "m5"
	FamilyM6           Family = "m6"
	FamilyASeries      Family = "a_series"
	FamilyAppleSilicon Family = "apple_silicon"
	FamilyUnknown      Family = "unknown"
)

// IsAppleSilicon returns true for any Apple ARM64 SoC family.
func (f Family) IsAppleSilicon() bool {
	switch f {
	case FamilyM1, FamilyM2, FamilyM3, FamilyM4, FamilyM5, FamilyM6, FamilyASeries, FamilyAppleSilicon:
		return true
	default:
		return false
	}
}

// DetectFamily classifies a Mac chip brand string and GOARCH into a Family.
func DetectFamily(brand, arch string) Family {
	b := strings.ToLower(strings.TrimSpace(brand))
	switch {
	case strings.Contains(b, "intel"):
		return FamilyIntel
	case strings.Contains(b, "apple m6"):
		return FamilyM6
	case strings.Contains(b, "apple m5"):
		return FamilyM5
	case strings.Contains(b, "apple m4"):
		return FamilyM4
	case strings.Contains(b, "apple m3"):
		return FamilyM3
	case strings.Contains(b, "apple m2"):
		return FamilyM2
	case strings.Contains(b, "apple m1"):
		return FamilyM1
	case strings.Contains(b, "apple a"):
		return FamilyASeries
	case strings.Contains(b, "apple"):
		return FamilyAppleSilicon
	case arch == "amd64":
		return FamilyIntel
	case arch == "arm64":
		return FamilyAppleSilicon
	default:
		return FamilyUnknown
	}
}
