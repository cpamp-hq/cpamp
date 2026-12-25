//go:build windows

package updatecheck

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

const maxLauncherTokenBytes = 4096

// readBoundedRegularTokenFile reads the Launcher auth token confined to its
// parent directory via os.OpenRoot, rejecting symlinks/reparse points and
// verifying same-file identity and size.
func readBoundedRegularTokenFile(path string) ([]byte, error) {
	cleaned := filepath.Clean(path)
	rootDir := filepath.Dir(cleaned)
	base := filepath.Base(cleaned)
	if base == "" || base == "." || base == ".." {
		return nil, errors.New("invalid token file path")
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
		return nil, errors.New("token file is not a regular file")
	}

	f, err := root.Open(base)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	statInfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !statInfo.Mode().IsRegular() || !os.SameFile(linfo, statInfo) {
		return nil, errors.New("token file identity changed or is not regular")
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
