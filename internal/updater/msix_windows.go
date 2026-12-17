//go:build windows

package updater

import (
	"syscall"
	"unsafe"
)

func isMSIXRuntime() bool {
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetCurrentPackageFullName")
	if proc.Find() != nil {
		return false
	}
	var length uint32
	// #nosec G103 -- Win32 GetCurrentPackageFullName FFI
	r1, _, _ := proc.Call(uintptr(unsafe.Pointer(&length)), 0)
	// ERROR_SUCCESS (0) or ERROR_INSUFFICIENT_BUFFER (122) indicates a package identity is present.
	return r1 == 0 || r1 == 122
}
