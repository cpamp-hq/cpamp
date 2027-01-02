//go:build !unix && !windows

package usage

import (
	"errors"
	"io/fs"
	"os"
	"path"
)

type anchoredArchiveDir interface {
	ReadDir(n int) ([]fs.DirEntry, error)
	LstatChild(name string) (os.FileInfo, error)
	OpenChildDir(name string) (anchoredArchiveDir, error)
	Close() error
}

type rootBackedDir struct {
	root    *os.Root
	ownRoot bool
	relPath string
	file    *os.File
}

func (d *rootBackedDir) ReadDir(n int) ([]fs.DirEntry, error) {
	return d.file.ReadDir(n)
}

func (d *rootBackedDir) LstatChild(name string) (os.FileInfo, error) {
	childRel := name
	if d.relPath != "." {
		childRel = path.Join(d.relPath, name)
	}
	return d.root.Lstat(childRel)
}

func (d *rootBackedDir) OpenChildDir(name string) (anchoredArchiveDir, error) {
	childRel := name
	if d.relPath != "." {
		childRel = path.Join(d.relPath, name)
	}
	f, err := d.root.Open(childRel)
	if err != nil {
		return nil, err
	}
	info, statErr := f.Stat()
	if statErr != nil || !info.IsDir() {
		_ = f.Close()
		if statErr != nil {
			return nil, statErr
		}
		return nil, errors.New("not a directory")
	}
	return &rootBackedDir{
		root:    d.root,
		ownRoot: false,
		relPath: childRel,
		file:    f,
	}, nil
}

func (d *rootBackedDir) Close() error {
	var firstErr error
	if d.file != nil {
		firstErr = d.file.Close()
	}
	if d.ownRoot && d.root != nil {
		if err := d.root.Close(); firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func openAnchoredArchiveRoot(archiveDir string) (anchoredArchiveDir, string, error) {
	if err := rejectExistingSymlinkComponents(archiveDir); err != nil {
		return nil, "archive_directory_symlink_rejected", err
	}
	rootInfo, err := os.Lstat(archiveDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "archive_directory_not_found", err
		}
		return nil, "archive_directory_unreadable", err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		return nil, "archive_directory_symlink_rejected", errors.New("archive root is a symlink")
	}
	if !rootInfo.IsDir() {
		return nil, "archive_directory_not_dir", errors.New("archive root is not a directory")
	}
	rootFS, openRootErr := os.OpenRoot(archiveDir)
	if openRootErr != nil {
		return nil, "archive_directory_unreadable", openRootErr
	}
	openedDir, openDotErr := rootFS.Open(".")
	if openDotErr != nil {
		_ = rootFS.Close()
		return nil, "archive_directory_unreadable", openDotErr
	}
	openedInfo, openedStatErr := openedDir.Stat()
	if openedStatErr != nil || !openedInfo.IsDir() || !os.SameFile(rootInfo, openedInfo) {
		_ = openedDir.Close()
		_ = rootFS.Close()
		return nil, "archive_directory_symlink_rejected", errors.New("archive root identity changed")
	}
	return &rootBackedDir{
		root:    rootFS,
		ownRoot: true,
		relPath: ".",
		file:    openedDir,
	}, "", nil
}
