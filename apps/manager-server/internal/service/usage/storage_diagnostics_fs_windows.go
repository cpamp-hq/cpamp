//go:build windows

package usage

import (
	"errors"
	"io/fs"
	"os"
	"path"

	"golang.org/x/sys/windows"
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

type windowsDirIdentity struct {
	volumeSerial uint32
	indexHigh    uint32
	indexLow     uint32
}

func readWindowsHandleDirIdentity(handle windows.Handle) (windowsDirIdentity, uint32, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return windowsDirIdentity{}, 0, err
	}
	return windowsDirIdentity{
		volumeSerial: info.VolumeSerialNumber,
		indexHigh:    info.FileIndexHigh,
		indexLow:     info.FileIndexLow,
	}, info.FileAttributes, nil
}

func openAnchoredArchiveRoot(archiveDir string) (anchoredArchiveDir, string, error) {
	if err := rejectExistingSymlinkComponents(archiveDir); err != nil {
		return nil, "archive_directory_symlink_rejected", err
	}
	pathPtr, err := windows.UTF16PtrFromString(archiveDir)
	if err != nil {
		return nil, "archive_directory_unreadable", err
	}
	pinnedHandle, err := windows.CreateFile(
		pathPtr,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, "archive_directory_not_found", err
		}
		return nil, "archive_directory_unreadable", err
	}
	pinnedID, attrs, idErr := readWindowsHandleDirIdentity(pinnedHandle)
	_ = windows.CloseHandle(pinnedHandle)
	if idErr != nil {
		return nil, "archive_directory_unreadable", idErr
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil, "archive_directory_symlink_rejected", errors.New("archive root is a reparse point")
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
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
	openedID, openedAttrs, openedIDErr := readWindowsHandleDirIdentity(windows.Handle(openedDir.Fd()))
	if openedIDErr != nil || openedAttrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || openedID != pinnedID {
		_ = openedDir.Close()
		_ = rootFS.Close()
		return nil, "archive_directory_symlink_rejected", errors.New("archive root identity changed during open")
	}
	return &rootBackedDir{
		root:    rootFS,
		ownRoot: true,
		relPath: ".",
		file:    openedDir,
	}, "", nil
}
