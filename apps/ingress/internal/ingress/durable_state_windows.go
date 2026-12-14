//go:build windows

package ingress

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	winFileFlagOpenReparsePoint = 0x00200000
	winFileFlagBackupSemantics  = 0x02000000
	winLockfileFailImmediately  = 0x00000001
	winLockfileExclusiveLock    = 0x00000002
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
)

func verifyDirNoFollow(dir string) error {
	pathp, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return &os.PathError{Op: "lstat", Path: dir, Err: err}
	}
	attrs, err := syscall.GetFileAttributes(pathp)
	if err != nil {
		return &os.PathError{Op: "GetFileAttributes", Path: dir, Err: err}
	}
	if attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
	}
	if attrs&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}

	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		winFileFlagBackupSemantics|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	var bhfi syscall.ByHandleFileInformation
	infoErr := syscall.GetFileInformationByHandle(h, &bhfi)
	closeErr := syscall.CloseHandle(h)
	if infoErr != nil {
		return &os.PathError{Op: "GetFileInformationByHandle", Path: dir, Err: infoErr}
	}
	if closeErr != nil {
		return &os.PathError{Op: "CloseHandle", Path: dir, Err: closeErr}
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	return nil
}

func verifyRegularFileNotSymlink(path string) error {
	pathp, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	attrs, err := syscall.GetFileAttributes(pathp)
	if err != nil {
		pathErr := &os.PathError{Op: "GetFileAttributes", Path: path, Err: err}
		if errors.Is(pathErr, os.ErrNotExist) {
			return nil
		}
		return pathErr
	}
	if attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("durable state file %q must not be a symlink or reparse point", path)
	}
	if attrs&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("durable state file %q is not a regular file", path)
	}
	return nil
}

func verifyWinRegularHandle(h syscall.Handle, path string) error {
	fileType, err := syscall.GetFileType(h)
	if err != nil {
		return &os.PathError{Op: "GetFileType", Path: path, Err: err}
	}
	if fileType != syscall.FILE_TYPE_DISK {
		return fmt.Errorf("durable state file %q is not a regular disk file", path)
	}
	var bhfi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &bhfi); err != nil {
		return &os.PathError{Op: "GetFileInformationByHandle", Path: path, Err: err}
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("durable state file %q must not be a symlink or reparse point", path)
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("durable state file %q is not a regular file", path)
	}
	return nil
}

func openFileNoFollowRead(path string) (*os.File, error) {
	pathp, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := verifyWinRegularHandle(h, path); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func openTempFileNoFollow(path string) (*os.File, error) {
	pathp, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.CREATE_NEW,
		syscall.FILE_ATTRIBUTE_NORMAL|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := verifyWinRegularHandle(h, path); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func syncDirectoryNoFollow(dir string) error {
	return verifyDirNoFollow(dir)
}

func acquireExclusiveLockNoFollow(lockPath string) (*os.File, error) {
	if err := verifyRegularFileNotSymlink(lockPath); err != nil {
		return nil, err
	}
	pathp, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: lockPath, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("open durable state lock %q: %w", lockPath, &os.PathError{Op: "open", Path: lockPath, Err: err})
	}
	if err := verifyWinRegularHandle(h, lockPath); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	var ol syscall.Overlapped
	r1, _, e1 := procLockFileEx.Call(
		uintptr(h),
		uintptr(winLockfileExclusiveLock|winLockfileFailImmediately),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		_ = syscall.CloseHandle(h)
		if e1 != nil && e1 != syscall.Errno(0) {
			return nil, fmt.Errorf("acquire exclusive lock on %q: %w", lockPath, e1)
		}
		return nil, fmt.Errorf("acquire exclusive lock on %q: LockFileEx failed", lockPath)
	}
	return os.NewFile(uintptr(h), lockPath), nil
}

func releaseExclusiveLock(f *os.File) error {
	if f == nil {
		return nil
	}
	var ol syscall.Overlapped
	var unlockErr error
	r1, _, e1 := procUnlockFileEx.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			unlockErr = e1
		} else {
			unlockErr = errors.New("UnlockFileEx failed")
		}
	}
	closeErr := f.Close()
	return errors.Join(unlockErr, closeErr)
}
