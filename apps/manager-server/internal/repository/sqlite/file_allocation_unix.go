//go:build unix

package sqlite

import (
	"fmt"
	"os"
	"syscall"
)

// FileAllocatedBytes returns the physical disk bytes allocated for a regular
// file via POSIX stat(2) st_blocks (always measured in 512-byte blocks).
// Returns (nil, false) when physical allocation cannot be reliably obtained.
func FileAllocatedBytes(_ string, info os.FileInfo) (*int64, bool) {
	allocated, _, _, ok := FileAllocatedBytesWithKey("", info)
	return allocated, ok
}

// FilePhysicalKey returns a stable (device, inode) identity for deduplicating
// hard-linked physical disk allocation on Unix platforms.
func FilePhysicalKey(info os.FileInfo) (string, bool) {
	if info == nil {
		return "", false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return "", false
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), true
}

// FileAllocatedBytesWithKey returns physical disk allocation together with a
// stable physical file identity for hard-link deduplication.
func FileAllocatedBytesWithKey(_ string, info os.FileInfo) (*int64, string, bool, bool) {
	if info == nil {
		return nil, "", false, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil || st.Blocks < 0 {
		return nil, "", false, false
	}
	allocated := int64(st.Blocks) * 512
	return &allocated, fmt.Sprintf("%d:%d", st.Dev, st.Ino), true, true
}

// FileAllocatedBytesFromStat extracts physical disk allocation and stable
// physical file identity strictly from an already-anchored os.FileInfo without
// reopening any filesystem path.
func FileAllocatedBytesFromStat(info os.FileInfo) (*int64, string, bool, bool) {
	return FileAllocatedBytesWithKey("", info)
}
