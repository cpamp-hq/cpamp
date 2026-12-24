//go:build windows

package nativeservice

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

// readRegularFileUnderRoot opens relPath strictly confined beneath rootDir
// using Go's os.OpenRoot, preventing ancestor/leaf symlink or reparse-point
// escapes before reading up to maxBytes.
func readRegularFileUnderRoot(rootDir, relPath string, maxBytes int64) ([]byte, error) {
	rootInfo, err := os.Lstat(rootDir)
	if err != nil {
		return nil, err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, errors.New("root directory is a symlink or not a directory")
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	linfo, err := root.Lstat(relPath)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}

	f, err := root.Open(relPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		return nil, errors.New("file identity changed or not regular")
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

func readBoundedRegularPath(path string, maxBytes int64) ([]byte, error) {
	return readRegularFileUnderRoot(filepath.Dir(path), filepath.Base(path), maxBytes)
}
