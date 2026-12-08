//go:build !linux && !windows

package upgrade

import "syscall"

func statfsTypeName(_ *syscall.Statfs_t) string {
	return ""
}
