//go:build !windows

package nativeservice

func defaultTrustedWindowsSystemDir() string {
	return ""
}
