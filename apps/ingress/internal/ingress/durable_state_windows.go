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
	winFileFlagWriteThrough     = 0x80000000
	winLockfileFailImmediately  = 0x00000001
	winLockfileExclusiveLock    = 0x00000002
	winMoveFileReplaceExisting  = 0x00000001
	winMoveFileWriteThrough     = 0x00000008
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
	procMoveFileExW  = modKernel32.NewProc("MoveFileExW")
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

// openTempFileNoFollow creates a unique temporary file without following
// symlinks or reparse points, opening it with FILE_FLAG_WRITE_THROUGH so
// writes bypass lazy OS cache deferrals. Combined with FlushFileBuffers
// (tmpFile.Sync()) and same-volume MoveFileExW(MOVEFILE_REPLACE_EXISTING |
// MOVEFILE_WRITE_THROUGH), committed quota state survives abrupt process
// termination (TerminateProcess / crash). Note that Windows provides no
// universal POSIX-equivalent directory fsync across all filesystems and
// storage controllers, so power-loss durability beyond NTFS write-through
// relies on the two-file pendingEpochReset / fail-closed startup recovery.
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
		syscall.FILE_ATTRIBUTE_NORMAL|winFileFlagOpenReparsePoint|winFileFlagWriteThrough,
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

// renameFileAtomic atomically replaces destPath with tmpPath on the same
// volume using Win32 MoveFileExW with MOVEFILE_REPLACE_EXISTING and
// MOVEFILE_WRITE_THROUGH. Process-crash durability is preserved once the
// write-through temp file is synced and renamed; on power loss, Windows
// metadata flush semantics depend on the underlying NTFS/volume driver.
func renameFileAtomic(tmpPath, destPath string) error {
	fromPtr, err := syscall.UTF16PtrFromString(tmpPath)
	if err != nil {
		return &os.PathError{Op: "MoveFileExW", Path: tmpPath, Err: err}
	}
	toPtr, err := syscall.UTF16PtrFromString(destPath)
	if err != nil {
		return &os.PathError{Op: "MoveFileExW", Path: destPath, Err: err}
	}
	r1, _, e1 := procMoveFileExW.Call(
		uintptr(unsafe.Pointer(fromPtr)),
		uintptr(unsafe.Pointer(toPtr)),
		uintptr(winMoveFileReplaceExisting|winMoveFileWriteThrough),
	)
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return &os.PathError{Op: "MoveFileExW", Path: destPath, Err: e1}
		}
		return &os.PathError{Op: "MoveFileExW", Path: destPath, Err: errors.New("MoveFileExW failed")}
	}
	return nil
}

// isWindowsDirSyncFallbackErr reports Windows filesystem/ACL errors indicating
// that directory-handle opening or FlushFileBuffers is not permitted or not
// supported by the volume (e.g. restricted directory ACLs, FAT32/exFAT/SMB).
func isWindowsDirSyncFallbackErr(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) ||
		errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.Errno(1)) || // ERROR_INVALID_FUNCTION
		errors.Is(err, syscall.Errno(50)) || // ERROR_NOT_SUPPORTED
		errors.Is(err, errors.ErrUnsupported)
}

// syncDirectoryNoFollow validates that dir is a real non-reparse directory and
// flushes the directory handle with FlushFileBuffers when permitted by the
// volume/ACL. If Windows returns ERROR_ACCESS_DENIED, ERROR_INVALID_FUNCTION,
// or ERROR_NOT_SUPPORTED for directory-handle opening or flushing (e.g.,
// restricted directory ACLs or non-NTFS volumes), it falls back cleanly after
// verifyDirNoFollow because temp-file FILE_FLAG_WRITE_THROUGH + FlushFileBuffers
// + MoveFileExW(MOVEFILE_WRITE_THROUGH) already provide the process-crash
// durability boundary on Windows.
func syncDirectoryNoFollow(dir string) error {
	if err := verifyDirNoFollow(dir); err != nil {
		return err
	}
	pathp, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		winFileFlagBackupSemantics|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		if isWindowsDirSyncFallbackErr(err) {
			return nil
		}
		return &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	var bhfi syscall.ByHandleFileInformation
	if infoErr := syscall.GetFileInformationByHandle(h, &bhfi); infoErr != nil {
		_ = syscall.CloseHandle(h)
		return &os.PathError{Op: "GetFileInformationByHandle", Path: dir, Err: infoErr}
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = syscall.CloseHandle(h)
		return fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = syscall.CloseHandle(h)
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	flushErr := syscall.FlushFileBuffers(h)
	closeErr := syscall.CloseHandle(h)
	if flushErr != nil && !isWindowsDirSyncFallbackErr(flushErr) {
		return errors.Join(&os.PathError{Op: "FlushFileBuffers", Path: dir, Err: flushErr}, closeErr)
	}
	if closeErr != nil {
		return &os.PathError{Op: "CloseHandle", Path: dir, Err: closeErr}
	}
	return nil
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
