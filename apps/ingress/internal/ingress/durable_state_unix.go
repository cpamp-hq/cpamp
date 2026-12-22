//go:build !windows

package ingress

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

func resolveUnixDirTarget(dir string) (string, []string, error) {
	clean := filepath.Clean(dir)
	if clean == "" || clean == "." {
		return "", nil, errors.New("durable state directory path is empty")
	}
	absTarget, err := filepath.Abs(clean)
	if err != nil {
		return "", nil, fmt.Errorf("resolve durable state directory %q: %w", dir, err)
	}
	target := filepath.Clean(absTarget)
	if filepath.Dir(target) == target {
		return "", nil, fmt.Errorf("durable state directory %q must not be filesystem root", dir)
	}
	trimmed := strings.TrimPrefix(target, "/")
	if trimmed == "" {
		return "", nil, fmt.Errorf("durable state directory %q must not be filesystem root", dir)
	}
	elems := strings.Split(trimmed, "/")
	for _, elem := range elems {
		if elem == "" || elem == "." || elem == ".." {
			return "", nil, fmt.Errorf("durable state directory %q contains invalid path component %q", dir, elem)
		}
	}
	return target, elems, nil
}

func unixStatDevIno(info os.FileInfo) (dev uint64, ino uint64, uid uint32, ok bool) {
	if info == nil {
		return 0, 0, 0, false
	}
	sysStat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || sysStat == nil {
		return 0, 0, 0, false
	}
	return uint64(sysStat.Dev), uint64(sysStat.Ino), sysStat.Uid, true
}


// isAllowedUnixAncestorSymlink permits only exact OS-scoped, root-owned
// well-known ancestor symlinks with verified readlink targets (darwin /var, /tmp,
// /etc -> private/*; non-darwin Unix /var/run -> /run or ../run, /var/lock ->
// /run/lock or ../run/lock) while rejecting the target directory itself and all
// other symlinked ancestors (even when owned by uid 0).
func isAllowedUnixAncestorSymlink(cur, target string, info os.FileInfo) bool {
	return isAllowedUnixAncestorSymlinkForOS(runtime.GOOS, cur, target, info, os.Readlink)
}

func isAllowedUnixAncestorSymlinkForOS(goos, cur, target string, info os.FileInfo, readlink func(string) (string, error)) bool {
	if cur == target || info == nil || readlink == nil {
		return false
	}
	sysStat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || sysStat == nil || sysStat.Uid != 0 {
		return false
	}
	var allowedTargets []string
	switch goos {
	case "darwin":
		switch cur {
		case "/var":
			allowedTargets = []string{"private/var", "/private/var"}
		case "/tmp":
			allowedTargets = []string{"private/tmp", "/private/tmp"}
		case "/etc":
			allowedTargets = []string{"private/etc", "/private/etc"}
		default:
			return false
		}
	default:
		switch cur {
		case "/var/run":
			allowedTargets = []string{"/run", "../run"}
		case "/var/lock":
			allowedTargets = []string{"/run/lock", "../run/lock"}
		default:
			return false
		}
	}
	linkTarget, err := readlink(cur)
	if err != nil {
		return false
	}
	for _, want := range allowedTargets {
		if linkTarget == want {
			return true
		}
	}
	return false
}


func verifyDirNoFollowIdentity(dir string) (durableDirIdentity, error) {
	f, id, err := openVerifiedDirFD(dir)
	if err != nil {
		return durableDirIdentity{}, err
	}
	if closeErr := f.Close(); closeErr != nil {
		return durableDirIdentity{}, fmt.Errorf("close durable state directory %q: %w", dir, closeErr)
	}
	return id, nil
}

func verifyDirNoFollow(dir string) error {
	_, err := verifyDirNoFollowIdentity(dir)
	return err
}

func verifyRegularFileNotSymlink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("durable state file %q must not be a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("durable state file %q is not a regular file", path)
	}
	return nil
}

func openFileNoFollowRead(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("durable state file %q must not be a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("durable state file %q is not a regular file", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	stat, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("durable state file %q is not a regular file", path)
	}
	return f, nil
}

func openTempFileNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}

func renameFileAtomic(tmpPath, destPath string) error {
	return os.Rename(tmpPath, destPath)
}

func syncDirectoryNoFollow(dir string) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	stat, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return statErr
	}
	if !stat.IsDir() {
		_ = f.Close()
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	return errors.Join(f.Sync(), f.Close())
}

func acquireExclusiveLockNoFollow(lockPath string) (*os.File, error) {
	if err := verifyRegularFileNotSymlink(lockPath); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open durable state lock %q: %w", lockPath, err)
	}
	stat, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat durable state lock %q: %w", lockPath, err)
	}
	if !stat.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("durable state lock %q is not a regular file", lockPath)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("acquire exclusive lock on %q: %w", lockPath, err)
	}
	return f, nil
}

func releaseExclusiveLock(f *os.File) error {
	if f == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	closeErr := f.Close()
	return errors.Join(unlockErr, closeErr)
}
