//go:build linux

package sqlite

import (
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

type sqliteOpenFunc func(*libc.TLS, uintptr, int32, int32) int32
type sqliteGetSystemCallFunc func(*libc.TLS, uintptr, uintptr) sqlite3.Tsqlite3_syscall_ptr
type sqliteSetSystemCallFunc func(*libc.TLS, uintptr, uintptr, sqlite3.Tsqlite3_syscall_ptr) int32

var (
	vfsOpenHookOnce sync.Once
	vfsOpenHookErr  error
	origSQLiteOpen  sqliteOpenFunc
	installedOpenFP sqlite3.Tsqlite3_syscall_ptr
)

func init() {
	installProtectedRegularSafeOpen()
}

// installProtectedRegularSafeOpen overrides SQLite's "unix" VFS "open" syscall
// once per process so O_CREAT is never passed when opening an existing file.
//
// Under Linux fs.protected_regular=2, opening an existing file in a sticky
// group/world-writable directory owned by another UID with O_CREAT fails with
// EACCES even for UID 0, causing SQLite to downgrade the database to read-only.
func installProtectedRegularSafeOpen() {
	vfsOpenHookOnce.Do(func() {
		vfsOpenHookErr = installProtectedRegularSafeOpenOnce()
	})
}

func installProtectedRegularSafeOpenOnce() error {
	tls := libc.NewTLS()
	defer tls.Close()

	cUnix, err := libc.CString("unix")
	if err != nil {
		return fmt.Errorf("allocate SQLite VFS name: %w", err)
	}
	defer libc.Xfree(tls, cUnix)

	cOpen, err := libc.CString("open")
	if err != nil {
		return fmt.Errorf("allocate SQLite syscall name: %w", err)
	}
	defer libc.Xfree(tls, cOpen)

	pVfs := sqlite3.Xsqlite3_vfs_find(tls, cUnix)
	if pVfs == 0 {
		return fmt.Errorf("SQLite unix VFS not found")
	}
	vfs := (*sqlite3.Tsqlite3_vfs)(cPtr(pVfs))
	if vfs.FiVersion < 3 {
		return fmt.Errorf("SQLite unix VFS version %d does not support syscall overrides", vfs.FiVersion)
	}
	if vfs.FxGetSystemCall == 0 || vfs.FxSetSystemCall == 0 {
		return fmt.Errorf("SQLite unix VFS syscall override hooks are unavailable")
	}

	getSyscall := fpToFunc[sqliteGetSystemCallFunc](vfs.FxGetSystemCall)
	setSyscall := fpToFunc[sqliteSetSystemCallFunc](vfs.FxSetSystemCall)

	origOpenFP := getSyscall(tls, pVfs, cOpen)
	if origOpenFP == 0 {
		return fmt.Errorf("SQLite unix VFS open syscall pointer is nil")
	}
	hookFP := funcToFP[sqliteOpenFunc](safeSQLiteUnixOpen)
	if origOpenFP == hookFP {
		return fmt.Errorf("SQLite unix VFS open syscall hook already installed without original target")
	}
	origSQLiteOpen = fpToFunc[sqliteOpenFunc](origOpenFP)
	rc := setSyscall(tls, pVfs, cOpen, hookFP)
	if rc != sqlite3.SQLITE_OK {
		origSQLiteOpen = nil
		return fmt.Errorf("install SQLite unix VFS open syscall hook: rc=%d", rc)
	}
	installedOpenFP = hookFP
	return nil
}

// safeSQLiteUnixOpen splits O_CREAT (without O_EXCL) into an existing-file open
// without O_CREAT followed by atomic O_CREAT|O_EXCL only on ENOENT.
func safeSQLiteUnixOpen(tls *libc.TLS, path uintptr, flags int32, mode int32) int32 {
	flags |= unix.O_NOFOLLOW
	if flags&unix.O_CREAT != 0 && flags&unix.O_EXCL == 0 {
		noCreateFlags := flags &^ unix.O_CREAT
		const maxCreateRetries = 8
		for range maxCreateRetries {
			if fd := origSQLiteOpen(tls, path, noCreateFlags, mode); fd >= 0 {
				return fd
			}
			if readErrno(tls) != int32(unix.ENOENT) {
				return -1
			}
			if fd := origSQLiteOpen(tls, path, flags|unix.O_EXCL, mode); fd >= 0 {
				return fd
			}
			if readErrno(tls) != int32(unix.EEXIST) {
				return -1
			}
		}
		return origSQLiteOpen(tls, path, noCreateFlags, mode)
	}
	return origSQLiteOpen(tls, path, flags, mode)
}

func readErrno(tls *libc.TLS) int32 {
	return *(*int32)(cPtr(libc.X__errno_location(tls)))
}

func cPtr(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

func funcToFP[T any](f T) uintptr {
	return *(*uintptr)(unsafe.Pointer(&struct{ f T }{f}))
}

func fpToFunc[T any](fp uintptr) T {
	return *(*T)(unsafe.Pointer(&struct{ uintptr }{fp}))
}
