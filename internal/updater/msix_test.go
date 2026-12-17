package updater

import "testing"

func TestIsMSIXDistribution(t *testing.T) {
	cases := []struct {
		dist string
		want bool
	}{
		{"", false},
		{"standalone", false},
		{"msix", true},
		{"MSIX", true},
		{"  MsIx \n", true},
	}
	for _, tc := range cases {
		if got := IsMSIXDistribution(tc.dist); got != tc.want {
			t.Errorf("IsMSIXDistribution(%q) = %v, want %v", tc.dist, got, tc.want)
		}
	}
}

func TestManagedByForProcess(t *testing.T) {
	prev := DefaultDistribution
	t.Cleanup(func() {
		DefaultDistribution = prev
	})

	DefaultDistribution = ""
	if got := ManagedByForProcess(); got != "" {
		t.Fatalf("ManagedByForProcess() with empty DefaultDistribution = %q, want empty", got)
	}

	DefaultDistribution = "msix"
	if got := ManagedByForProcess(); got != ManagedByMicrosoftStore {
		t.Fatalf("ManagedByForProcess() with msix DefaultDistribution = %q, want %q", got, ManagedByMicrosoftStore)
	}
}
