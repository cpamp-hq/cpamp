//go:build !windows

package nativeservice

import "os"

func currentEffectiveUID() int {
	return os.Geteuid()
}
