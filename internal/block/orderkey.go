package block

import (
	"errors"
	"fmt"
	"strings"
)

const (
	// Base62Alphabet is the ASCII byte-ordered base-62 alphabet for fractional order keys.
	Base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

	// MaxOrderKeyBytes is the length threshold above which siblings should be rebalanced.
	MaxOrderKeyBytes = 48

	// MaxCommonPrefixBytes is the adjacent-key prefix length above which siblings should be rebalanced.
	MaxCommonPrefixBytes = 40

	base62MidIdx = 31 // 'V'
)

// ErrInvalidOrderKey is returned when order key bounds or characters are invalid.
var ErrInvalidOrderKey = errors.New("invalid order key")

func base62Index(b byte) int {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0')
	case b >= 'A' && b <= 'Z':
		return 10 + int(b-'A')
	case b >= 'a' && b <= 'z':
		return 36 + int(b-'a')
	default:
		return -1
	}
}

// IsValidOrderKey reports whether key is a non-empty valid base-62 order key.
func IsValidOrderKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		if base62Index(key[i]) < 0 {
			return false
		}
	}
	return true
}

// KeyBetween returns a base-62 fractional key strictly between lo and hi in ASCII byte order.
// An empty lo denotes the lower sentinel 0; an empty hi or "~" denotes the upper sentinel 1.
func KeyBetween(lo, hi string) (string, error) {
	if lo == "~" {
		return "", fmt.Errorf("%w: lower bound cannot be upper sentinel '~'", ErrInvalidOrderKey)
	}
	if lo != "" && !IsValidOrderKey(lo) {
		return "", fmt.Errorf("%w: invalid lower bound %q", ErrInvalidOrderKey, lo)
	}
	if hi == "~" {
		hi = ""
	}
	if hi != "" && !IsValidOrderKey(hi) {
		return "", fmt.Errorf("%w: invalid upper bound %q", ErrInvalidOrderKey, hi)
	}
	if lo != "" && hi != "" && lo >= hi {
		return "", fmt.Errorf("%w: lower bound %q must be < upper bound %q", ErrInvalidOrderKey, lo, hi)
	}

	prefix := make([]byte, 0, len(lo)+4)
	i := 0
	for {
		loIdx := 0
		if i < len(lo) {
			loIdx = base62Index(lo[i])
		}

		hiIdx := len(Base62Alphabet)
		if hi != "" {
			if i < len(hi) {
				hiIdx = base62Index(hi[i])
			} else {
				// hi ended while matching prefix; no string can sit between lo and hi here.
				return "", fmt.Errorf("%w: no key exists between %q and %q", ErrInvalidOrderKey, lo, hi)
			}
		}

		if loIdx+1 < hiIdx {
			mid := (loIdx + hiIdx + 1) / 2
			if lo == "" && hi == "" {
				mid = base62MidIdx
			}
			prefix = append(prefix, Base62Alphabet[mid])
			key := string(prefix)
			if !(lo < key && (hi == "" || key < hi)) {
				return "", fmt.Errorf("%w: generated key %q out of bounds (%q, %q)", ErrInvalidOrderKey, key, lo, hi)
			}
			return key, nil
		}

		if loIdx == hiIdx {
			// If lo already ended and hi has '0' at the final position (e.g. hi == lo + "0"),
			// no string exists strictly between lo and hi unless prefix already forms a valid shorter key.
			if i >= len(lo) && hi != "" && hiIdx == 0 && i+1 == len(hi) {
				cand := string(prefix)
				if cand != "" && lo < cand && cand < hi {
					return cand, nil
				}
				return "", fmt.Errorf("%w: no key exists between %q and %q", ErrInvalidOrderKey, lo, hi)
			}
			prefix = append(prefix, Base62Alphabet[loIdx])
			i++
			continue
		}

		// Adjacent digits (loIdx + 1 == hiIdx): emit lower digit and open upper bound.
		prefix = append(prefix, Base62Alphabet[loIdx])
		hi = ""
		i++
	}
}

// NeedsRebalance reports whether any key exceeds MaxOrderKeyBytes (48) or any
// adjacent pair shares a common prefix longer than MaxCommonPrefixBytes (40).
func NeedsRebalance(keys []string) bool {
	for i, k := range keys {
		if len(k) > MaxOrderKeyBytes {
			return true
		}
		if i > 0 && commonPrefixLen(keys[i-1], k) > MaxCommonPrefixBytes {
			return true
		}
	}
	return false
}

func commonPrefixLen(a, b string) int {
	limit := len(a)
	if len(b) < limit {
		limit = len(b)
	}
	for i := 0; i < limit; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return limit
}

// RebalanceKeys generates n strictly increasing, evenly spaced 4-digit base-62 keys
// (avoiding trailing '0' so subsequent KeyBetween prepends always succeed).
func RebalanceKeys(n int) []string {
	// Total 4-digit base-62 keys not ending in '0': 62 * 62 * 62 * 61 = 14,538,008.
	return rebalanceKeys(n, 62*62*62*61)
}

func rebalanceKeys(n, cap4 int) []string {
	if n <= 0 {
		return nil
	}
	const nonZeroLast = 61
	const base = 62

	keys := make([]string, n)
	if n <= cap4 {
		for i := 0; i < n; i++ {
			idx := int64(i+1) * int64(cap4) / int64(n+1)
			if i > 0 && idx <= int64(i)*int64(cap4)/int64(n+1) {
				idx = int64(i)*int64(cap4)/int64(n+1) + 1
			}
			if idx >= int64(cap4) {
				idx = int64(cap4 - 1)
			}
			d3 := 1 + int(idx%nonZeroLast)
			rem := idx / nonZeroLast
			d2 := int(rem % base)
			rem /= base
			d1 := int(rem % base)
			d0 := int(rem / base)
			keys[i] = string([]byte{
				Base62Alphabet[d0],
				Base62Alphabet[d1],
				Base62Alphabet[d2],
				Base62Alphabet[d3],
			})
		}
		return keys
	}

	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.Reset()
		v := i + 1
		var buf [6]byte
		buf[5] = Base62Alphabet[1+(v%nonZeroLast)]
		v /= nonZeroLast
		for pos := 4; pos >= 0; pos-- {
			buf[pos] = Base62Alphabet[v%base]
			v /= base
		}
		keys[i] = string(buf[:])
	}
	return keys
}
