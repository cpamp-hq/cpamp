//go:build windows

package runtime

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

const maxRuntimeTokenBytes = 4096

// readBoundedRegularTokenFile reads a transport token file confined to its
// parent directory via os.OpenRoot, rejecting symlinks/reparse points and
// capping size.
func readBoundedRegularTokenFile(path string) ([]byte, error) {
	cleaned := filepath.Clean(path)
	rootDir := filepath.Dir(cleaned)
	base := filepath.Base(cleaned)
	if base == "" || base == "." || base == ".." {
		return nil, errors.New("invalid Runtime transport token path")
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	linfo, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("Runtime transport token file is not a regular file")
	}

	f, err := root.Open(base)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		return nil, errors.New("Runtime transport token file identity changed or is not regular")
	}

	data, err := io.ReadAll(io.LimitReader(f, maxRuntimeTokenBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRuntimeTokenBytes {
		return nil, errors.New("Runtime transport token file exceeds maximum size")
	}
	return data, nil
}
