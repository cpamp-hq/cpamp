//go:build !unix && !windows

package sqlite

import "os"

// FileAllocatedBytes returns (nil, false) on platforms where physical disk
// allocation cannot be reliably obtained.
func FileAllocatedBytes(_ string, _ os.FileInfo) (*int64, bool) {
	return nil, false
}

// FilePhysicalKey returns ("", false) on unsupported platforms.
func FilePhysicalKey(_ os.FileInfo) (string, bool) {
	return "", false
}

// FileAllocatedBytesWithKey returns (nil, "", false, false) on unsupported platforms.
func FileAllocatedBytesWithKey(_ string, _ os.FileInfo) (*int64, string, bool, bool) {
	return nil, "", false, false
}

// FileAllocatedBytesFromStat returns (nil, "", false, false) on unsupported platforms.
func FileAllocatedBytesFromStat(_ os.FileInfo) (*int64, string, bool, bool) {
	return nil, "", false, false
}
