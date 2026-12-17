package updater

import "strings"

// ManagedByMicrosoftStore identifies installations packaged and updated via the Microsoft Store (MSIX).
const ManagedByMicrosoftStore = "Microsoft Store"

// DefaultDistribution is injected at build time via -ldflags "-X .../internal/updater.DefaultDistribution=msix"
// for Windows MSIX packages.
var DefaultDistribution = ""

// IsMSIXDistribution reports whether dist identifies an MSIX package build.
func IsMSIXDistribution(dist string) bool {
	return strings.EqualFold(strings.TrimSpace(dist), "msix")
}

// ManagedByForProcess returns the external package manager name if this process
// is running as a store-managed installation (for example, Windows MSIX), or ""
// for self-managed installations.
func ManagedByForProcess() string {
	if IsMSIXDistribution(DefaultDistribution) || isMSIXRuntime() {
		return ManagedByMicrosoftStore
	}
	return ""
}
