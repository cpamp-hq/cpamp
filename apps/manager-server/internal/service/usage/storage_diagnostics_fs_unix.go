//go:build unix

package usage

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// anchoredArchiveFS abstracts a root-contained, symlink-safe directory walker.
// On Unix it uses the single O_RDONLY|O_DIRECTORY|O_NOFOLLOW|O_NONBLOCK root FD
// with openat(2) and fstatat(2, AT_SYMLINK_NOFOLLOW), eliminating both mutable-path
// reopens and FIFO blocking completely.
type anchoredArchiveDir interface {
	ReadDir(n int) ([]fs.DirEntry, error)
	LstatChild(name string) (os.FileInfo, error)
	OpenChildDir(name string) (anchoredArchiveDir, error)
	Close() error
}

type unixAnchoredDir struct {
	file *os.File
}

func (d *unixAnchoredDir) ReadDir(n int) ([]fs.DirEntry, error) {
	return d.file.ReadDir(n)
}

func (d *unixAnchoredDir) LstatChild(name string) (os.FileInfo, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(int(d.file.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	return unixStatFileInfo{name: name, st: st}, nil
}

func (d *unixAnchoredDir) OpenChildDir(name string) (anchoredArchiveDir, error) {
	fd, err := unix.Openat(
		int(d.file.Fd()),
		name,
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC,
		0,
	)
	if err != nil {
		return nil, err
	}
	return &unixAnchoredDir{file: os.NewFile(uintptr(fd), name)}, nil
}

func (d *unixAnchoredDir) Close() error {
	if d == nil || d.file == nil {
		return nil
	}
	return d.file.Close()
}

// unixStatFileInfo adapts unix.Stat_t to os.FileInfo while preserving a
// *syscall.Stat_t Sys() value for FileAllocatedBytesFromStat and os.SameFile.
type unixStatFileInfo struct {
	name string
	st   unix.Stat_t
}

func (fi unixStatFileInfo) Name() string { return fi.name }
func (fi unixStatFileInfo) Size() int64  { return fi.st.Size }
func (fi unixStatFileInfo) Mode() fs.FileMode {
	mode := fs.FileMode(fi.st.Mode & 0o777)
	switch fi.st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		mode |= fs.ModeDir
	case unix.S_IFLNK:
		mode |= fs.ModeSymlink
	case unix.S_IFIFO:
		mode |= fs.ModeNamedPipe
	case unix.S_IFSOCK:
		mode |= fs.ModeSocket
	case unix.S_IFCHR:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	case unix.S_IFBLK:
		mode |= fs.ModeDevice
	}
	if fi.st.Mode&unix.S_ISUID != 0 {
		mode |= fs.ModeSetuid
	}
	if fi.st.Mode&unix.S_ISGID != 0 {
		mode |= fs.ModeSetgid
	}
	if fi.st.Mode&unix.S_ISVTX != 0 {
		mode |= fs.ModeSticky
	}
	return mode
}
func (fi unixStatFileInfo) ModTime() time.Time { return time.Unix(fi.st.Mtim.Unix()) }
func (fi unixStatFileInfo) IsDir() bool        { return fi.Mode().IsDir() }
func (fi unixStatFileInfo) Sys() any {
	return &syscall.Stat_t{
		Dev:    fi.st.Dev,
		Ino:    fi.st.Ino,
		Mode:   fi.st.Mode,
		Size:   fi.st.Size,
		Blocks: fi.st.Blocks,
	}
}

func openAnchoredArchiveRoot(archiveDir string) (anchoredArchiveDir, string, error) {
	if err := rejectExistingSymlinkComponents(archiveDir); err != nil {
		return nil, "archive_directory_symlink_rejected", err
	}
	fd, err := unix.Open(
		archiveDir,
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC,
		0,
	)
	if err != nil {
		switch {
		case errors.Is(err, syscall.ENOENT):
			return nil, "archive_directory_not_found", err
		case errors.Is(err, syscall.ELOOP):
			return nil, "archive_directory_symlink_rejected", err
		case errors.Is(err, syscall.ENOTDIR):
			return nil, "archive_directory_not_dir", err
		default:
			return nil, "archive_directory_unreadable", err
		}
	}
	f := os.NewFile(uintptr(fd), archiveDir)
	info, statErr := f.Stat()
	if statErr != nil || !info.IsDir() {
		_ = f.Close()
		return nil, "archive_directory_unreadable", statErr
	}
	return &unixAnchoredDir{file: f}, "", nil
}
