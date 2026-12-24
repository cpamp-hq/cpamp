//go:build unix

package credentiallineage

import (
	"os"

	"golang.org/x/sys/unix"
)

func openCaptureNoFollow(parent *os.Root, name string) (*os.File, error) {
	return parent.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}
