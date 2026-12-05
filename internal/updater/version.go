package updater

import (
	"fmt"
	"strconv"
	"strings"
)

// Semver represents a parsed semantic version (major.minor.patch[-prerelease]).
type Semver struct {
	Major int
	Minor int
	Patch int
	Pre   string
	Raw   string
}

// ParseVersion parses a semantic version string such as "v1.2.3" or "0.1.0-dev".
func ParseVersion(raw string) (Semver, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n\x00") {
		return Semver{}, fmt.Errorf("updater: invalid version %q", raw)
	}
	orig := s
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	core := s
	pre := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		core = s[:idx]
		pre = s[idx+1:]
		if pre == "" {
			return Semver{}, fmt.Errorf("updater: empty prerelease in version %q", raw)
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("updater: version %q must have major.minor.patch", raw)
	}
	maj, err := parseNonNegInt(parts[0])
	if err != nil {
		return Semver{}, fmt.Errorf("updater: invalid major version in %q: %w", raw, err)
	}
	min, err := parseNonNegInt(parts[1])
	if err != nil {
		return Semver{}, fmt.Errorf("updater: invalid minor version in %q: %w", raw, err)
	}
	pat, err := parseNonNegInt(parts[2])
	if err != nil {
		return Semver{}, fmt.Errorf("updater: invalid patch version in %q: %w", raw, err)
	}
	return Semver{
		Major: maj,
		Minor: min,
		Patch: pat,
		Pre:   pre,
		Raw:   orig,
	}, nil
}

func parseNonNegInt(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty component")
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("leading zero in %q", s)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid integer %q", s)
	}
	return n, nil
}

// IsDevVersion reports whether raw represents an unversioned local development build.
func IsDevVersion(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return s == "" || s == "dev" || s == "unknown"
}

// CompareVersion compares two versions. It returns -1 if a < b, 0 if a == b, and +1 if a > b.
// Unversioned "dev"/"unknown" strings are treated as 0.0.0-dev so any release tag compares newer.
func CompareVersion(a, b string) (int, error) {
	aDev := IsDevVersion(a)
	bDev := IsDevVersion(b)
	if aDev && bDev {
		return 0, nil
	}
	var va, vb Semver
	var err error
	if aDev {
		va = Semver{Major: 0, Minor: 0, Patch: 0, Pre: "dev", Raw: a}
	} else {
		va, err = ParseVersion(a)
		if err != nil {
			return 0, err
		}
	}
	if bDev {
		vb = Semver{Major: 0, Minor: 0, Patch: 0, Pre: "dev", Raw: b}
	} else {
		vb, err = ParseVersion(b)
		if err != nil {
			return 0, err
		}
	}
	return compareSemver(va, vb), nil
}

func compareSemver(a, b Semver) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	if a.Pre == b.Pre {
		return 0
	}
	if a.Pre == "" {
		return 1
	}
	if b.Pre == "" {
		return -1
	}
	return comparePreRelease(a.Pre, b.Pre)
}

func comparePreRelease(a, b string) int {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	n := len(ap)
	if len(bp) < n {
		n = len(bp)
	}
	for i := 0; i < n; i++ {
		ai, aErr := strconv.Atoi(ap[i])
		bi, bErr := strconv.Atoi(bp[i])
		switch {
		case aErr == nil && bErr == nil:
			if ai < bi {
				return -1
			}
			if ai > bi {
				return 1
			}
		case aErr == nil && bErr != nil:
			return -1
		case aErr != nil && bErr == nil:
			return 1
		default:
			if ap[i] < bp[i] {
				return -1
			}
			if ap[i] > bp[i] {
				return 1
			}
		}
	}
	if len(ap) < len(bp) {
		return -1
	}
	if len(ap) > len(bp) {
		return 1
	}
	return 0
}
