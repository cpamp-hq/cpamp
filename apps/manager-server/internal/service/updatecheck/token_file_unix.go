//go:build !windows

package updatecheck

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const maxLauncherTokenBytes = 4096

// readBoundedRegularTokenFile opens the parent directory non-blockingly with
// O_DIRECTORY|O_NONBLOCK (failing immediately on FIFO/non-directory parents),
// then opens the leaf via openat(O_NOFOLLOW|O_NONBLOCK) and reads at most
// maxLauncherTokenBytes from a verified regular file.
func readBoundedRegularTokenFile(path string) ([]byte, error) {
	cleaned := filepath.Clean(path)
	rootDir := filepath.Dir(cleaned)
	base := filepath.Base(cleaned)
	if base == "" || base == "." || base == ".." {
		return nil, errors.New("invalid token file path")
	}

	dirFD, err := unix.Open(rootDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dirFD)

	fd, err := unix.Openat(dirFD, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), cleaned)
	if f == nil {
		_ = unix.Close(fd)
		return nil, errors.New("failed to wrap token file descriptor")
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("token file is not a regular file")
	}

	data, err := io.ReadAll(io.LimitReader(f, maxLauncherTokenBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxLauncherTokenBytes {
		return nil, errors.New("token file exceeds maximum size")
	}
	return data, nil
}
