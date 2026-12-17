//go:build !windows

package updater

func isMSIXRuntime() bool {
	return false
}
