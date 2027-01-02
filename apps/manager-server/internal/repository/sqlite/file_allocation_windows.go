//go:build windows

package sqlite

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

type fileStandardInfo struct {
	AllocationSize int64
	EndOfFile      int64
	NumberOfLinks  uint32
	DeletePending  byte
	Directory      byte
	_              [2]byte
}

// FileAllocatedBytes queries AllocationSize for a regular file on Windows
// using a read-only metadata handle (without following symlinks).
// Returns (nil, false) if physical allocation cannot be reliably obtained.
func FileAllocatedBytes(path string, info os.FileInfo) (*int64, bool) {
	allocated, _, _, ok := FileAllocatedBytesWithKey(path, info)
	return allocated, ok
}

// FilePhysicalKey returns ("", false) when only os.FileInfo is supplied on Windows;
// callers needing hard-link deduplication should use FileAllocatedBytesWithKey.
func FilePhysicalKey(_ os.FileInfo) (string, bool) {
	return "", false
}

// FileAllocatedBytesWithKey queries AllocationSize AND stable NTFS file identity
// (VolumeSerialNumber, FileIndexHigh, FileIndexLow) from the same read-only
// metadata handle so hard-linked files are deduplicated accurately on Windows.
func FileAllocatedBytesWithKey(path string, info os.FileInfo) (*int64, string, bool, bool) {
	if info == nil || path == "" {
		return nil, "", false, false
	}
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, "", false, false
	}
	handle, err := windows.CreateFile(
		pathPtr,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, "", false, false
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	var standard fileStandardInfo
	err = windows.GetFileInformationByHandleEx(
		handle,
		windows.FileStandardInfo,
		(*byte)(unsafe.Pointer(&standard)),
		uint32(unsafe.Sizeof(standard)),
	)
	if err != nil || standard.AllocationSize < 0 {
		return nil, "", false, false
	}
	allocated := standard.AllocationSize

	var byHandle windows.ByHandleFileInformation
	if idErr := windows.GetFileInformationByHandle(handle, &byHandle); idErr == nil {
		key := fmt.Sprintf("%08x:%08x:%08x", byHandle.VolumeSerialNumber, byHandle.FileIndexHigh, byHandle.FileIndexLow)
		return &allocated, key, true, true
	}
	return &allocated, "", false, true
}

// FileAllocatedBytesFromStat omits physical allocation on Windows when only an
// anchored os.FileInfo is available so root-contained directory walks never
// reopen an unanchored absolute path outside os.Root.
func FileAllocatedBytesFromStat(_ os.FileInfo) (*int64, string, bool, bool) {
	return nil, "", false, false
}
