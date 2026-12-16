//go:build darwin || linux

package backup

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func directoryHasAncestor(path string, wanted os.FileInfo) (bool, error) {
	child := filepath.Join(path, "files")
	if entry, err := os.Lstat(child); err == nil && entry.IsDir() && os.SameFile(entry, wanted) && sameAttachmentMount(path, child) {
		info, err := os.Stat(path)
		return err == nil && os.SameFile(info, wanted), err
	}
	found, stopped, err := walkToAncestor(path, wanted)
	if stopped != nil && errors.Is(err, os.ErrPermission) && sameAttachmentMount(path, child) {
		// The forward walk already excluded wanted up to and including stopped.
		// If the attachment directory reaches stopped from below, both branches
		// are accounted for without searching the inaccessible parent.
		// The final directory may itself deny search. Identify its real leaf
		// from the parent, without entering the reserved subtree.
		resolved, resolveErr := filepath.EvalSymlinks(child)
		if resolveErr == nil && ordinaryAttachmentLeaf(resolved, wanted) {
			if below, _, _ := walkToAncestor(filepath.Dir(resolved), stopped); below {
				return false, nil
			}
		}
	}
	return found, err
}

func ordinaryAttachmentLeaf(path string, wanted os.FileInfo) bool {
	switch filepath.Base(path) {
	case ".", "..", "/":
		return false
	}
	entry, err := os.Lstat(path)
	return err == nil && entry.IsDir() && os.SameFile(entry, wanted) && sameAttachmentMount(filepath.Dir(path), path)
}

// Walk from the selected directory by descriptor. Return the last verified
// directory when opening its parent fails, even for a relative or deep path.
func walkToAncestor(path string, wanted os.FileInfo) (bool, os.FileInfo, error) {
	flags := ancestorSearchFlag | unix.O_DIRECTORY | unix.O_CLOEXEC
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return false, nil, &os.PathError{Op: "open backup directory", Path: path, Err: err}
	}
	dir := os.NewFile(uintptr(fd), path)
	defer func() { dir.Close() }()
	info, err := dir.Stat()
	if err != nil {
		return false, nil, err
	}
	if os.SameFile(info, wanted) {
		return true, nil, nil
	}
	for {
		fd, err := unix.Openat(int(dir.Fd()), "..", flags, 0)
		if err != nil {
			return false, info, &os.PathError{Op: "open parent directory", Path: path, Err: err}
		}
		dir.Close()
		dir = os.NewFile(uintptr(fd), "..")
		parent, err := dir.Stat()
		if err != nil || os.SameFile(info, parent) {
			return false, nil, err
		}
		if os.SameFile(parent, wanted) {
			return true, nil, nil
		}
		info = parent
	}
}
