//go:build !windows

package nativeservice

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// readRegularFileUnderRoot opens relPath strictly confined beneath anchorDir
// using non-blocking O_DIRECTORY|O_NOFOLLOW|O_NONBLOCK open/openat traversal
// at every single path component from anchorDir down to the leaf file.
// Neither anchorDir itself, any intermediate directory, nor the leaf file may
// be a symlink or FIFO, and no directory open can block on a FIFO.
func readRegularFileUnderRoot(anchorDir, relPath string, maxBytes int64) ([]byte, error) {
	if strings.TrimSpace(anchorDir) == "" || strings.TrimSpace(relPath) == "" || filepath.IsAbs(relPath) {
		return nil, errors.New("invalid anchored path")
	}
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	cleanParts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return nil, errors.New("path escapes root")
		}
		cleanParts = append(cleanParts, part)
	}
	if len(cleanParts) == 0 {
		return nil, errors.New("empty relative path")
	}

	curFD, err := unix.Open(anchorDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, mapUnixOpenErr(err)
	}
	defer func() {
		if curFD >= 0 {
			_ = unix.Close(curFD)
		}
	}()

	for _, dirPart := range cleanParts[:len(cleanParts)-1] {
		nextFD, openErr := unix.Openat(curFD, dirPart, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if openErr != nil {
			return nil, mapUnixOpenErr(openErr)
		}
		_ = unix.Close(curFD)
		curFD = nextFD
	}

	leaf := cleanParts[len(cleanParts)-1]
	leafFD, err := unix.Openat(curFD, leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, mapUnixOpenErr(err)
	}
	f := os.NewFile(uintptr(leafFD), leaf)
	if f == nil {
		_ = unix.Close(leafFD)
		return nil, errors.New("failed to wrap file descriptor")
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds read limit")
	}
	return data, nil
}

// readBoundedRegularPath reads a fixed trusted kernel pseudo-file such as
// /proc/self/cgroup without following symlinks and without blocking.
func readBoundedRegularPath(path string, maxBytes int64) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		_ = unix.Close(fd)
		return nil, errors.New("failed to wrap file descriptor")
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds read limit")
	}
	return data, nil
}

func mapUnixOpenErr(err error) error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return os.ErrNotExist
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return os.ErrPermission
	default:
		return err
	}
}
