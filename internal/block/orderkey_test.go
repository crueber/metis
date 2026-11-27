package block

import (
	"slices"
	"strings"
	"testing"
)

func TestKeyBetweenExamplesAndInvariants(t *testing.T) {
	cases := []struct {
		lo, hi string
		want   string
	}{
		{"", "", "V"},
		{"V", "", "l"},
		{"V", "~", "l"},
		{"a", "b", "aV"},
		{"a", "aV", "aG"},
		{"", "0001", "0000V"},
		{"0001", "0002", "0001V"},
	}

	for _, tc := range cases {
		got, err := KeyBetween(tc.lo, tc.hi)
		if err != nil {
			t.Fatalf("KeyBetween(%q, %q) unexpected error: %v", tc.lo, tc.hi, err)
		}
		if tc.want != "" && got != tc.want {
			t.Errorf("KeyBetween(%q, %q) = %q, want %q", tc.lo, tc.hi, got, tc.want)
		}
		if !(tc.lo < got) {
			t.Errorf("expected %q < %q", tc.lo, got)
		}
		if tc.hi != "" && tc.hi != "~" && !(got < tc.hi) {
			t.Errorf("expected %q < %q", got, tc.hi)
		}
		if !IsValidOrderKey(got) {
			t.Errorf("generated invalid key %q", got)
		}
	}
}

func TestKeyBetweenErrors(t *testing.T) {
	invalid := [][2]string{
		{"~", ""},
		{"!", ""},
		{"", "!"},
		{"b", "a"},
		{"a", "a"},
		{"", "0"},
		{"a", "a0"},
	}
	for _, tc := range invalid {
		if got, err := KeyBetween(tc[0], tc[1]); err == nil {
			t.Errorf("KeyBetween(%q, %q) = %q, want error", tc[0], tc[1], got)
		}
	}
}

func TestKeyBetweenPrependAndAppend(t *testing.T) {
	// Repeated prepends stay strictly ordered and valid.
	k := ""
	keys := make([]string, 0, 200)
	first, err := KeyBetween("", "")
	if err != nil {
		t.Fatal(err)
	}
	keys = append(keys, first)
	k = first
	for i := 0; i < 60; i++ {
		next, err := KeyBetween("", k)
		if err != nil {
			t.Fatalf("prepend %d (%q): %v", i, k, err)
		}
		if !(next < k) {
			t.Fatalf("prepend %d: %q not < %q", i, next, k)
		}
		keys = append(keys, next)
		k = next
	}
	slices.Reverse(keys)
	if !slices.IsSorted(keys) {
		t.Fatalf("prepended keys not sorted")
	}

	// Repeated appends stay strictly ordered.
	last := first
	for i := 0; i < 60; i++ {
		next, err := KeyBetween(last, "")
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		if !(last < next) {
			t.Fatalf("append %d: %q not < %q", i, last, next)
		}
		last = next
	}
}

func TestNeedsRebalanceAndRebalanceKeys(t *testing.T) {
	if NeedsRebalance(nil) {
		t.Error("empty keys should not need rebalance")
	}
	if NeedsRebalance([]string{"0001", "0002", "0003"}) {
		t.Error("short distinct keys should not need rebalance")
	}
	if !NeedsRebalance([]string{strings.Repeat("a", 49)}) {
		t.Error("expected >48 byte key to trigger rebalance")
	}
	longPrefix := strings.Repeat("V", 41)
	if !NeedsRebalance([]string{longPrefix + "2", longPrefix + "1a"}) {
		t.Error("expected >40 char common prefix to trigger rebalance")
	}
	if NeedsRebalance([]string{"abc", "ab"}) {
		t.Error("short keys with len(b)<len(a) should not need rebalance")
	}
	if got := rebalanceKeys(5, 2); len(got) != 5 || got[0] >= got[4] {
		t.Errorf("rebalanceKeys fallback unexpected: %v", got)
	}
	if IsValidOrderKey("") || IsValidOrderKey("abc!") {
		t.Error("expected empty and non-base62 keys to be invalid")
	}
	if _, err := KeyBetween("", "00"); err != nil {
		t.Fatalf("KeyBetween(\"\", \"00\") = %v", err)
	}

	if got := RebalanceKeys(0); got != nil {
		t.Errorf("RebalanceKeys(0) = %v, want nil", got)
	}

	for _, count := range []int{1, 2, 10, 200, 5000} {
		rebal := RebalanceKeys(count)
		if len(rebal) != count {
			t.Fatalf("RebalanceKeys(%d) len = %d", count, len(rebal))
		}
		if NeedsRebalance(rebal) {
			t.Fatalf("RebalanceKeys(%d) still needs rebalance", count)
		}
		for i, k := range rebal {
			if len(k) != 4 || !IsValidOrderKey(k) {
				t.Fatalf("RebalanceKeys(%d)[%d] = %q invalid", count, i, k)
			}
			if k[len(k)-1] == '0' {
				t.Fatalf("RebalanceKeys(%d)[%d] = %q ends in '0'", count, i, k)
			}
			if i > 0 && !(rebal[i-1] < k) {
				t.Fatalf("RebalanceKeys(%d) not strictly increasing at %d: %q >= %q", count, i, rebal[i-1], k)
			}
		}
	}
}

func FuzzOrderKey(f *testing.F) {
	f.Add([]byte{0, 1, 2, 0, 1, 2})
	f.Add([]byte{255, 128, 64, 32, 16, 8, 4, 2, 1})

	f.Fuzz(func(t *testing.T, ops []byte) {
		keys := make([]string, 0, 128)
		first, err := KeyBetween("", "")
		if err != nil {
			t.Fatalf("initial KeyBetween: %v", err)
		}
		keys = append(keys, first)

		seen := map[string]bool{first: true}
		for _, b := range ops {
			if len(keys) >= 200 {
				break
			}
			var lo, hi string
			var insertAt int
			switch int(b) % 3 {
			case 0: // prepend
				lo, hi = "", keys[0]
				insertAt = 0
			case 1: // append
				lo, hi = keys[len(keys)-1], "~"
				insertAt = len(keys)
			default: // bisect
				idx := int(b) % len(keys)
				if idx == len(keys)-1 {
					lo, hi = keys[idx], ""
					insertAt = len(keys)
				} else {
					lo, hi = keys[idx], keys[idx+1]
					insertAt = idx + 1
				}
			}

			k, err := KeyBetween(lo, hi)
			if err != nil {
				t.Fatalf("KeyBetween(%q, %q) error: %v", lo, hi, err)
			}
			if !(lo < k) || (hi != "" && hi != "~" && !(k < hi)) {
				t.Fatalf("order violated: %q < %q < %q", lo, k, hi)
			}
			if seen[k] {
				t.Fatalf("duplicate key generated: %q", k)
			}
			seen[k] = true
			keys = slices.Insert(keys, insertAt, k)

			if NeedsRebalance(keys) {
				rebal := RebalanceKeys(len(keys))
				if NeedsRebalance(rebal) {
					t.Fatalf("rebalanced keys still need rebalance")
				}
				keys = rebal
				seen = make(map[string]bool, len(keys))
				for i, rk := range keys {
					if len(rk) > MaxOrderKeyBytes {
						t.Fatalf("rebalanced key > 48B: %q", rk)
					}
					if i > 0 && !(keys[i-1] < rk) {
						t.Fatalf("rebalanced keys not sorted")
					}
					seen[rk] = true
				}
			}
		}
	})
}
