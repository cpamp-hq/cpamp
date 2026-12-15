//go:build !windows

package ingress

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func verifyDirNoFollow(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("durable state directory %q must not be a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("durable state directory %q has group or world permissions %#o (must be 0700 or stricter)", dir, perm)
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open durable state directory %q: %w", dir, err)
	}
	stat, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil {
		return fmt.Errorf("stat durable state directory %q: %w", dir, statErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close durable state directory %q: %w", dir, closeErr)
	}
	if !stat.IsDir() {
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	if perm := stat.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("durable state directory %q has group or world permissions %#o (must be 0700 or stricter)", dir, perm)
	}
	return nil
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
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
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
