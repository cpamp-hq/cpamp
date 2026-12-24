//go:build windows

package nativeservice

import (
	"syscall"
	"unsafe"
)

var (
	kernel32DLL         = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemDirW   = kernel32DLL.NewProc("GetSystemDirectoryW")
)

// defaultTrustedWindowsSystemDir queries the Win32 GetSystemDirectoryW API
// directly so System32 resolution never relies on inherited environment
// variables (SystemRoot/WINDIR) or PATH.
func defaultTrustedWindowsSystemDir() string {
	buf := make([]uint16, syscall.MAX_PATH+1)
	n, _, _ := procGetSystemDirW.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if n == 0 || int(n) >= len(buf) {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}
