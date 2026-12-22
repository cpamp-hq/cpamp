//go:build !windows && !linux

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

func verifyUnixRootMatchesLstat(root *os.Root, lstatInfo os.FileInfo, dir string) error {
	lDev, lIno, _, ok := unixStatDevIno(lstatInfo)
	if !ok {
		return fmt.Errorf("inspect durable state directory %q: missing unix stat info", dir)
	}
	dotStat, err := root.Stat(".")
	if err != nil {
		return fmt.Errorf("stat walked durable state directory %q: %w", dir, err)
	}
	if !dotStat.IsDir() {
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	rDev, rIno, _, ok := unixStatDevIno(dotStat)
	if !ok {
		return fmt.Errorf("inspect walked durable state directory %q: missing unix stat info", dir)
	}
	if lDev != rDev || lIno != rIno {
		return fmt.Errorf("durable state directory %q changed during traversal (dev/ino mismatch)", dir)
	}
	return nil
}

func openResolvedUnixSymlinkRoot(dir, componentPath, linkTarget string) (*os.Root, error) {
	var resolved string
	if strings.HasPrefix(linkTarget, "/") {
		resolved = filepath.Clean(linkTarget)
	} else {
		resolved = filepath.Clean(filepath.Join(filepath.Dir(componentPath), linkTarget))
	}
	if resolved == "/" || !strings.HasPrefix(resolved, "/") {
		return nil, fmt.Errorf("durable state directory %q has invalid allowed symlink target %q", dir, linkTarget)
	}
	elems := strings.Split(strings.TrimPrefix(resolved, "/"), "/")
	curRoot, err := os.OpenRoot("/")
	if err != nil {
		return nil, fmt.Errorf("open root directory for %q: %w", dir, err)
	}
	for _, elem := range elems {
		if elem == "" || elem == "." || elem == ".." {
			_ = curRoot.Close()
			return nil, fmt.Errorf("durable state directory %q has invalid allowed symlink target %q", dir, linkTarget)
		}
		info, err := curRoot.Lstat(elem)
		if err != nil {
			_ = curRoot.Close()
			return nil, fmt.Errorf("inspect symlink target component %q for %q: %w", elem, dir, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			_ = curRoot.Close()
			return nil, fmt.Errorf("durable state directory %q has nested symlink in target %q", dir, resolved)
		}
		if !info.IsDir() {
			_ = curRoot.Close()
			return nil, fmt.Errorf("durable state directory %q has non-directory symlink target %q", dir, resolved)
		}
		nextRoot, err := curRoot.OpenRoot(elem)
		_ = curRoot.Close()
		if err != nil {
			return nil, fmt.Errorf("open symlink target component %q for %q: %w", elem, dir, err)
		}
		if err := verifyUnixRootMatchesLstat(nextRoot, info, dir); err != nil {
			_ = nextRoot.Close()
			return nil, err
		}
		curRoot = nextRoot
	}
	return curRoot, nil
}

func createPrivateDirNoFollow(dir string) error {
	target, elems, err := resolveUnixDirTarget(dir)
	if err != nil {
		return err
	}
	curRoot, err := os.OpenRoot("/")
	if err != nil {
		return fmt.Errorf("open root directory for %q: %w", dir, err)
	}
	defer func() {
		if curRoot != nil {
			_ = curRoot.Close()
		}
	}()

	for i := range len(elems) - 1 {
		elem := elems[i]
		componentPath := "/" + strings.Join(elems[:i+1], "/")
		info, err := curRoot.Lstat(elem)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("inspect durable state path component %q: %w", componentPath, err)
			}
			mkErr := curRoot.Mkdir(elem, 0o700)
			if mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return fmt.Errorf("create durable state ancestor directory %q: %w", componentPath, mkErr)
			}
			info, err = curRoot.Lstat(elem)
			if err != nil {
				return fmt.Errorf("inspect durable state path component %q: %w", componentPath, err)
			}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			var linkTarget string
			allowed := isAllowedUnixAncestorSymlinkForOS(runtime.GOOS, componentPath, target, info, func(string) (string, error) {
				lt, rErr := curRoot.Readlink(elem)
				if rErr != nil {
					return "", rErr
				}
				linkTarget = lt
				return lt, nil
			})
			if !allowed {
				return fmt.Errorf("durable state directory %q has symlinked ancestor %q", dir, componentPath)
			}
			resolvedRoot, rErr := openResolvedUnixSymlinkRoot(dir, componentPath, linkTarget)
			if rErr != nil {
				return rErr
			}
			_ = curRoot.Close()
			curRoot = resolvedRoot
			continue
		}
		if !info.IsDir() {
			return fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, componentPath)
		}
		nextRoot, err := curRoot.OpenRoot(elem)
		if err != nil {
			return fmt.Errorf("open durable state ancestor directory %q: %w", componentPath, err)
		}
		if err := verifyUnixRootMatchesLstat(nextRoot, info, dir); err != nil {
			_ = nextRoot.Close()
			return err
		}
		_ = curRoot.Close()
		curRoot = nextRoot
	}

	leafName := elems[len(elems)-1]
	if err := curRoot.Mkdir(leafName, 0o700); err != nil {
		return fmt.Errorf("create durable state directory %q: %w", dir, err)
	}
	leafInfo, err := curRoot.Lstat(leafName)
	if err != nil {
		return fmt.Errorf("inspect created durable state directory %q: %w", dir, err)
	}
	if leafInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("durable state directory %q must not be a symlink", dir)
	}
	if !leafInfo.IsDir() {
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	lDev, lIno, _, ok := unixStatDevIno(leafInfo)
	if !ok {
		return fmt.Errorf("inspect created durable state directory %q: missing unix stat info", dir)
	}

	f, err := os.OpenFile(target, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open created durable state directory %q: %w", dir, err)
	}
	stat, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return fmt.Errorf("stat created durable state directory %q: %w", dir, statErr)
	}
	if !stat.IsDir() {
		_ = f.Close()
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	fDev, fIno, fUID, ok := unixStatDevIno(stat)
	if !ok {
		_ = f.Close()
		return fmt.Errorf("inspect owner of durable state directory %q: missing unix stat info", dir)
	}
	if fDev != lDev || fIno != lIno {
		_ = f.Close()
		return fmt.Errorf("durable state directory %q changed during creation (dev/ino mismatch)", dir)
	}
	expectedUID := uint32(os.Geteuid())
	if fUID != expectedUID {
		_ = f.Close()
		return fmt.Errorf("durable state directory %q is owned by uid %d (must be owned by uid %d)", dir, fUID, expectedUID)
	}
	chmodErr := f.Chmod(0o700)
	closeErr := f.Close()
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
	curRoot, err := os.OpenRoot("/")
	if err != nil {
		return fmt.Errorf("open root directory for %q: %w", dir, err)
	}
	defer func() {
		if curRoot != nil {
			_ = curRoot.Close()
		}
	}()

	for i, elem := range elems {
		componentPath := "/" + strings.Join(elems[:i+1], "/")
		info, err := curRoot.Lstat(elem)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("inspect durable state path component %q: %w", componentPath, err)
		}
		isLeaf := i == len(elems)-1
		if info.Mode()&os.ModeSymlink != 0 {
			var linkTarget string
			allowed := isAllowedUnixAncestorSymlinkForOS(runtime.GOOS, componentPath, target, info, func(string) (string, error) {
				lt, rErr := curRoot.Readlink(elem)
				if rErr != nil {
					return "", rErr
				}
				linkTarget = lt
				return lt, nil
			})
			if !allowed {
				if isLeaf {
					return fmt.Errorf("durable state directory %q must not be a symlink", dir)
				}
				return fmt.Errorf("durable state directory %q has symlinked ancestor %q", dir, componentPath)
			}
			resolvedRoot, rErr := openResolvedUnixSymlinkRoot(dir, componentPath, linkTarget)
			if rErr != nil {
				return rErr
			}
			_ = curRoot.Close()
			curRoot = resolvedRoot
			continue
		}
		if isLeaf {
			break
		}
		if !info.IsDir() {
			return fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, componentPath)
		}
		nextRoot, err := curRoot.OpenRoot(elem)
		if err != nil {
			return fmt.Errorf("open durable state ancestor directory %q: %w", componentPath, err)
		}
		if err := verifyUnixRootMatchesLstat(nextRoot, info, dir); err != nil {
			_ = nextRoot.Close()
			return err
		}
		_ = curRoot.Close()
		curRoot = nextRoot
	}
	return nil
}

func openVerifiedDirFD(dir string) (*os.File, durableDirIdentity, error) {
	target, elems, err := resolveUnixDirTarget(dir)
	if err != nil {
		return nil, durableDirIdentity{}, err
	}
	curRoot, err := os.OpenRoot("/")
	if err != nil {
		return nil, durableDirIdentity{}, fmt.Errorf("open root directory for %q: %w", dir, err)
	}
	defer func() {
		if curRoot != nil {
			_ = curRoot.Close()
		}
	}()

	for i, elem := range elems {
		componentPath := "/" + strings.Join(elems[:i+1], "/")
		isLeaf := i == len(elems)-1
		info, err := curRoot.Lstat(elem)
		if err != nil {
			if isLeaf {
				return nil, durableDirIdentity{}, err
			}
			return nil, durableDirIdentity{}, fmt.Errorf("inspect durable state path component %q: %w", componentPath, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			var linkTarget string
			allowed := isAllowedUnixAncestorSymlinkForOS(runtime.GOOS, componentPath, target, info, func(string) (string, error) {
				lt, rErr := curRoot.Readlink(elem)
				if rErr != nil {
					return "", rErr
				}
				linkTarget = lt
				return lt, nil
			})
			if !allowed {
				if isLeaf {
					return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q must not be a symlink", dir)
				}
				return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has symlinked ancestor %q", dir, componentPath)
			}
			resolvedRoot, rErr := openResolvedUnixSymlinkRoot(dir, componentPath, linkTarget)
			if rErr != nil {
				return nil, durableDirIdentity{}, rErr
			}
			_ = curRoot.Close()
			curRoot = resolvedRoot
			continue
		}
		if !info.IsDir() {
			if isLeaf {
				return nil, durableDirIdentity{}, fmt.Errorf("durable state path %q is not a directory", dir)
			}
			return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, componentPath)
		}
		if isLeaf {
			if perm := info.Mode().Perm(); perm&0o077 != 0 {
				return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has group or world permissions %#o (must be 0700 or stricter)", dir, perm)
			}
		}
		nextRoot, err := curRoot.OpenRoot(elem)
		if err != nil {
			if isLeaf {
				return nil, durableDirIdentity{}, fmt.Errorf("open durable state directory %q: %w", dir, err)
			}
			return nil, durableDirIdentity{}, fmt.Errorf("open durable state ancestor directory %q: %w", componentPath, err)
		}
		if err := verifyUnixRootMatchesLstat(nextRoot, info, dir); err != nil {
			_ = nextRoot.Close()
			return nil, durableDirIdentity{}, err
		}
		_ = curRoot.Close()
		curRoot = nextRoot
	}

	rootStat, err := curRoot.Stat(".")
	if err != nil {
		return nil, durableDirIdentity{}, fmt.Errorf("stat durable state directory %q: %w", dir, err)
	}
	if !rootStat.IsDir() {
		return nil, durableDirIdentity{}, fmt.Errorf("durable state path %q is not a directory", dir)
	}
	if perm := rootStat.Mode().Perm(); perm&0o077 != 0 {
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has group or world permissions %#o (must be 0700 or stricter)", dir, perm)
	}
	rootDev, rootIno, rootUID, ok := unixStatDevIno(rootStat)
	if !ok {
		return nil, durableDirIdentity{}, fmt.Errorf("inspect owner of durable state directory %q: missing unix stat info", dir)
	}
	expectedUID := uint32(os.Geteuid())
	if rootUID != expectedUID {
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q is owned by uid %d (must be owned by uid %d)", dir, rootUID, expectedUID)
	}

	f, err := os.OpenFile(target, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, durableDirIdentity{}, fmt.Errorf("open durable state directory %q: %w", dir, err)
	}
	stat, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return nil, durableDirIdentity{}, fmt.Errorf("stat durable state directory %q: %w", dir, statErr)
	}
	if !stat.IsDir() {
		_ = f.Close()
		return nil, durableDirIdentity{}, fmt.Errorf("durable state path %q is not a directory", dir)
	}
	if perm := stat.Mode().Perm(); perm&0o077 != 0 {
		_ = f.Close()
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q has group or world permissions %#o (must be 0700 or stricter)", dir, perm)
	}
	fDev, fIno, fUID, ok := unixStatDevIno(stat)
	if !ok {
		_ = f.Close()
		return nil, durableDirIdentity{}, fmt.Errorf("inspect owner of durable state directory %q: missing unix stat info", dir)
	}
	if fDev != rootDev || fIno != rootIno {
		_ = f.Close()
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q changed identity during verification (dev/ino mismatch)", dir)
	}
	if fUID != expectedUID {
		_ = f.Close()
		return nil, durableDirIdentity{}, fmt.Errorf("durable state directory %q is owned by uid %d (must be owned by uid %d)", dir, fUID, expectedUID)
	}
	return f, durableDirIdentity{valid: true, dev: fDev, ino: fIno}, nil
}
