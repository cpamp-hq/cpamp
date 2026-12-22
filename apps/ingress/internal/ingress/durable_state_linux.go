//go:build linux

package ingress

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// linuxOPath matches Linux UAPI O_PATH (010000000 / 0x200000) across supported
// Linux architectures (amd64, arm64, 386, arm, riscv64, ppc64le, s390x).
// Opening ancestor directories with O_PATH|O_NOFOLLOW requires only execute
// (traverse) permission on the parent and zero read permission on the target,
// allowing multi-UID execute-only ancestors (such as 01771 /data owned by
// root:cpamp-manager) to be traversed safely without following symlinks.
const (
	linuxOPath   = 0x200000
	linuxATFDCWD = -100
)

type linuxStatFileInfo struct {
	name string
	st   syscall.Stat_t
}

func (fi linuxStatFileInfo) Name() string { return fi.name }
func (fi linuxStatFileInfo) Size() int64  { return fi.st.Size }
func (fi linuxStatFileInfo) Mode() os.FileMode {
	mode := os.FileMode(fi.st.Mode & 0o777)
	switch fi.st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		mode |= os.ModeDir
	case syscall.S_IFLNK:
		mode |= os.ModeSymlink
	case syscall.S_IFIFO:
		mode |= os.ModeNamedPipe
	case syscall.S_IFSOCK:
		mode |= os.ModeSocket
	case syscall.S_IFCHR:
		mode |= os.ModeDevice | os.ModeCharDevice
	case syscall.S_IFBLK:
		mode |= os.ModeDevice
	}
	if fi.st.Mode&syscall.S_ISUID != 0 {
		mode |= os.ModeSetuid
	}
	if fi.st.Mode&syscall.S_ISGID != 0 {
		mode |= os.ModeSetgid
	}
	if fi.st.Mode&syscall.S_ISVTX != 0 {
		mode |= os.ModeSticky
	}
	return mode
}
func (fi linuxStatFileInfo) ModTime() time.Time { return time.Unix(fi.st.Mtim.Sec, fi.st.Mtim.Nsec) }
func (fi linuxStatFileInfo) IsDir() bool        { return fi.st.Mode&syscall.S_IFMT == syscall.S_IFDIR }
func (fi linuxStatFileInfo) Sys() any           { st := fi.st; return &st }

func linuxOpenat(dirFD int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := syscall.Openat(dirFD, name, flags, mode)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return fd, err
	}
}

func linuxFstat(fd int) (syscall.Stat_t, error) {
	var st syscall.Stat_t
	for {
		err := syscall.Fstat(fd, &st)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return st, err
	}
}

func linuxMkdirat(dirFD int, name string, mode uint32) error {
	for {
		err := syscall.Mkdirat(dirFD, name, mode)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return err
	}
}

func linuxFchmod(fd int, mode uint32) error {
	for {
		err := syscall.Fchmod(fd, mode)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return err
	}
}

func linuxReadlinkat(dirFD int, name string) (string, error) {
	namePtr, err := syscall.BytePtrFromString(name)
	if err != nil {
		return "", err
	}
	for size := 128; size <= 65536; size *= 2 {
		buf := make([]byte, size)
		var (
			r0 uintptr
			e1 syscall.Errno
		)
		for {
			r0, _, e1 = syscall.Syscall6(
				syscall.SYS_READLINKAT,
				uintptr(dirFD),
				uintptr(unsafe.Pointer(namePtr)),
				uintptr(unsafe.Pointer(&buf[0])),
				uintptr(len(buf)),
				0,
				0,
			)
			if e1 == syscall.EINTR {
				continue
			}
			break
		}
		if e1 != 0 {
			return "", e1
		}
		n := int(r0)
		if n < 0 {
			return "", syscall.EINVAL
		}
		if n < len(buf) {
			return string(buf[:n]), nil
		}
	}
	return "", syscall.ENAMETOOLONG
}

func openLinuxRootPathFD(dir string) (int, error) {
	fd, err := linuxOpenat(linuxATFDCWD, "/", linuxOPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open root directory for %q: %w", dir, err)
	}
	return fd, nil
}

func openResolvedLinuxSymlinkFD(dir, componentPath, linkTarget string) (int, error) {
	var resolved string
	if strings.HasPrefix(linkTarget, "/") {
		resolved = filepath.Clean(linkTarget)
	} else {
		resolved = filepath.Clean(filepath.Join(filepath.Dir(componentPath), linkTarget))
	}
	if resolved == "/" || !strings.HasPrefix(resolved, "/") {
		return -1, fmt.Errorf("durable state directory %q has invalid allowed symlink target %q", dir, linkTarget)
	}
	elems := strings.Split(strings.TrimPrefix(resolved, "/"), "/")
	curFD, err := openLinuxRootPathFD(dir)
	if err != nil {
		return -1, err
	}
	for _, elem := range elems {
		if elem == "" || elem == "." || elem == ".." {
			_ = syscall.Close(curFD)
			return -1, fmt.Errorf("durable state directory %q has invalid allowed symlink target %q", dir, linkTarget)
		}
		nextFD, err := linuxOpenat(curFD, elem, linuxOPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		_ = syscall.Close(curFD)
		if err != nil {
			return -1, fmt.Errorf("open symlink target component %q for %q: %w", elem, dir, err)
		}
		st, err := linuxFstat(nextFD)
		if err != nil {
			_ = syscall.Close(nextFD)
			return -1, fmt.Errorf("inspect symlink target component %q for %q: %w", elem, dir, err)
		}
		if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
			_ = syscall.Close(nextFD)
			return -1, fmt.Errorf("durable state directory %q has nested symlink in target %q", dir, resolved)
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			_ = syscall.Close(nextFD)
			return -1, fmt.Errorf("durable state directory %q has non-directory symlink target %q", dir, resolved)
		}
		curFD = nextFD
	}
	return curFD, nil
}

func createPrivateDirNoFollow(dir string) error {
	target, elems, err := resolveUnixDirTarget(dir)
	if err != nil {
		return err
	}
	curFD, err := openLinuxRootPathFD(dir)
	if err != nil {
		return err
	}
	defer func() {
		if curFD >= 0 {
			_ = syscall.Close(curFD)
		}
	}()

	for i := range len(elems) - 1 {
		elem := elems[i]
		componentPath := "/" + strings.Join(elems[:i+1], "/")
		childFD, err := linuxOpenat(curFD, elem, linuxOPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			if !errors.Is(err, syscall.ENOENT) {
				return fmt.Errorf("open durable state ancestor directory %q: %w", componentPath, err)
			}
			if mkErr := linuxMkdirat(curFD, elem, 0o700); mkErr != nil && !errors.Is(mkErr, syscall.EEXIST) {
				return fmt.Errorf("create durable state ancestor directory %q: %w", componentPath, mkErr)
			}
			childFD, err = linuxOpenat(curFD, elem, linuxOPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			if err != nil {
				return fmt.Errorf("open durable state ancestor directory %q: %w", componentPath, err)
			}
		}
		st, err := linuxFstat(childFD)
		if err != nil {
			_ = syscall.Close(childFD)
			return fmt.Errorf("inspect durable state path component %q: %w", componentPath, err)
		}
		if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
			var linkTarget string
			allowed := isAllowedUnixAncestorSymlinkForOS(runtime.GOOS, componentPath, target, linuxStatFileInfo{name: elem, st: st}, func(string) (string, error) {
				lt, rErr := linuxReadlinkat(childFD, "")
				if rErr != nil {
					return "", rErr
				}
				linkTarget = lt
				return lt, nil
			})
			_ = syscall.Close(childFD)
			if !allowed {
				return fmt.Errorf("durable state directory %q has symlinked ancestor %q", dir, componentPath)
			}
			resolvedFD, rErr := openResolvedLinuxSymlinkFD(dir, componentPath, linkTarget)
			if rErr != nil {
				return rErr
			}
			_ = syscall.Close(curFD)
			curFD = resolvedFD
			continue
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			_ = syscall.Close(childFD)
			return fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, componentPath)
		}
		_ = syscall.Close(curFD)
		curFD = childFD
	}

	leafName := elems[len(elems)-1]
	if err := linuxMkdirat(curFD, leafName, 0o700); err != nil {
		return fmt.Errorf("create durable state directory %q: %w", dir, &os.PathError{Op: "mkdir", Path: dir, Err: err})
	}
	leafFD, err := linuxOpenat(curFD, leafName, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open created durable state directory %q: %w", dir, err)
	}
	leafSt, err := linuxFstat(leafFD)
	if err != nil {
		_ = syscall.Close(leafFD)
		return fmt.Errorf("stat created durable state directory %q: %w", dir, err)
	}
	if leafSt.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		_ = syscall.Close(leafFD)
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	expectedUID := uint32(os.Geteuid())
	if leafSt.Uid != expectedUID {
		_ = syscall.Close(leafFD)
		return fmt.Errorf("durable state directory %q is owned by uid %d (must be owned by uid %d)", dir, leafSt.Uid, expectedUID)
	}
	chmodErr := linuxFchmod(leafFD, 0o700)
	closeErr := syscall.Close(leafFD)
	if chmodErr != nil {
		return fmt.Errorf("chmod durable state directory %q: %w", dir, chmodErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close durable state directory %q: %w", dir, closeErr)
	}
	return nil
}

func verifyAncestorDirsNoSymlink(dir string) error {
	target, elems, err := resolveUnixDirTarget(dir)
	if err != nil {
		return err
	}
	curFD, err := openLinuxRootPathFD(dir)
	if err != nil {
		return err
	}
	defer func() {
		if curFD >= 0 {
			_ = syscall.Close(curFD)
		}
	}()

	for i, elem := range elems {
		componentPath := "/" + strings.Join(elems[:i+1], "/")
		isLeaf := i == len(elems)-1
		childFD, err := linuxOpenat(curFD, elem, linuxOPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			if errors.Is(err, syscall.ENOENT) {
				return nil
			}
			if isLeaf {
				return fmt.Errorf("open durable state directory %q: %w", dir, err)
			}
			return fmt.Errorf("open durable state ancestor directory %q: %w", componentPath, err)
		}
		st, err := linuxFstat(childFD)
		if err != nil {
			_ = syscall.Close(childFD)
			return fmt.Errorf("inspect durable state path component %q: %w", componentPath, err)
		}
		if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
			var linkTarget string
			allowed := isAllowedUnixAncestorSymlinkForOS(runtime.GOOS, componentPath, target, linuxStatFileInfo{name: elem, st: st}, func(string) (string, error) {
				lt, rErr := linuxReadlinkat(childFD, "")
				if rErr != nil {
					return "", rErr
				}
				linkTarget = lt
				return lt, nil
			})
			_ = syscall.Close(childFD)
			if !allowed {
				if isLeaf {
					return fmt.Errorf("durable state directory %q must not be a symlink", dir)
				}
				return fmt.Errorf("durable state directory %q has symlinked ancestor %q", dir, componentPath)
			}
			resolvedFD, rErr := openResolvedLinuxSymlinkFD(dir, componentPath, linkTarget)
			if rErr != nil {
				return rErr
			}
			_ = syscall.Close(curFD)
			curFD = resolvedFD
			continue
		}
		if isLeaf {
			_ = syscall.Close(childFD)
			break
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			_ = syscall.Close(childFD)
			return fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, componentPath)
		}
		_ = syscall.Close(curFD)
		curFD = childFD
	}
	return nil
}

func openVerifiedDirFD(dir string) (*os.File, durableDirIdentity, error) {
	target, elems, err := resolveUnixDirTarget(dir)
	if err != nil {
		return nil, durableDirIdentity{}, err
	}
	curFD, err := openLinuxRootPathFD(dir)
	if err != nil {
		return nil, durableDirIdentity{}, err
	}
	defer func() {
		if curFD >= 0 {
			_ = syscall.Close(curFD)
		}
	}()

	for i := range len(elems) - 1 {
		elem := elems[i]
		componentPath := "/" + strings.Join(elems[:i+1], "/")
		childFD, err := linuxOpenat(curFD, elem, linuxOPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			return nil, durableDirIdentity{}, fmt.Errorf("open durable state ancestor directory %q: %w", componentPath, err)
		}
		st, err := linuxFstat(childFD)
		if err != nil {
			_ = syscall.Close(childFD)
			return nil, durableDirIdentity{}, fmt.Errorf("inspect durable state path component %q: %w", componentPath, err)
		}
		if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
			var linkTarget string
			allowed := isAllowedUnixAncestorSymlinkForOS(runtime.GOOS, componentPath, target, linuxStatFileInfo{name: elem, st: st}, func(string) (string, error) {
				lt, rErr := linuxReadlinkat(childFD, "")
				if rErr != nil {
					return "", rErr
				}
				linkTarget = lt
				return lt, nil
			})
			_ = syscall.Close(childFD)
			if !allowed {
				return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has symlinked ancestor %q", dir, componentPath)
			}
			resolvedFD, rErr := openResolvedLinuxSymlinkFD(dir, componentPath, linkTarget)
			if rErr != nil {
				return nil, durableDirIdentity{}, rErr
			}
			_ = syscall.Close(curFD)
			curFD = resolvedFD
			continue
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			_ = syscall.Close(childFD)
			return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, componentPath)
		}
		_ = syscall.Close(curFD)
		curFD = childFD
	}

	leafName := elems[len(elems)-1]
	probeFD, err := linuxOpenat(curFD, leafName, linuxOPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, durableDirIdentity{}, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	probeSt, err := linuxFstat(probeFD)
	_ = syscall.Close(probeFD)
	if err != nil {
		return nil, durableDirIdentity{}, fmt.Errorf("inspect durable state directory %q: %w", dir, err)
	}
	if probeSt.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q must not be a symlink", dir)
	}
	if probeSt.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return nil, durableDirIdentity{}, fmt.Errorf("durable state path %q is not a directory", dir)
	}
	if perm := os.FileMode(probeSt.Mode & 0o777); perm&0o077 != 0 {
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has group or world permissions %#o (must be 0700 or stricter)", dir, perm)
	}

	leafFD, err := linuxOpenat(curFD, leafName, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, durableDirIdentity{}, fmt.Errorf("open durable state directory %q: %w", dir, err)
	}
	leafSt, err := linuxFstat(leafFD)
	if err != nil {
		_ = syscall.Close(leafFD)
		return nil, durableDirIdentity{}, fmt.Errorf("stat durable state directory %q: %w", dir, err)
	}
	if leafSt.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		_ = syscall.Close(leafFD)
		return nil, durableDirIdentity{}, fmt.Errorf("durable state path %q is not a directory", dir)
	}
	if perm := os.FileMode(leafSt.Mode & 0o777); perm&0o077 != 0 {
		_ = syscall.Close(leafFD)
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has group or world permissions %#o (must be 0700 or stricter)", dir, perm)
	}
	if uint64(leafSt.Dev) != uint64(probeSt.Dev) || uint64(leafSt.Ino) != uint64(probeSt.Ino) {
		_ = syscall.Close(leafFD)
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q changed identity during verification (dev/ino mismatch)", dir)
	}
	expectedUID := uint32(os.Geteuid())
	if leafSt.Uid != expectedUID {
		_ = syscall.Close(leafFD)
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q is owned by uid %d (must be owned by uid %d)", dir, leafSt.Uid, expectedUID)
	}
	return os.NewFile(uintptr(leafFD), target), durableDirIdentity{
		valid: true,
		dev:   uint64(leafSt.Dev),
		ino:   uint64(leafSt.Ino),
	}, nil
}
