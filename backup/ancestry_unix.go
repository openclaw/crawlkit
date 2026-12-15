//go:build darwin || linux

package backup

import (
	"os"

	"golang.org/x/sys/unix"
)

// Walk from the selected directory by descriptor. A relative caller can reach
// this directory even when no usable absolute pathname fits the platform limit.
func directoryHasAncestor(path string, wanted os.FileInfo) (bool, error) {
	flags := ancestorSearchFlag | unix.O_DIRECTORY | unix.O_CLOEXEC
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return false, &os.PathError{Op: "open backup directory", Path: path, Err: err}
	}
	dir := os.NewFile(uintptr(fd), path)
	defer func() { dir.Close() }()
	info, err := dir.Stat()
	if err != nil {
		return false, err
	}
	for {
		if os.SameFile(info, wanted) {
			return true, nil
		}
		fd, err := unix.Openat(int(dir.Fd()), "..", flags, 0)
		if err != nil {
			return false, &os.PathError{Op: "open parent directory", Path: path, Err: err}
		}
		dir.Close()
		dir = os.NewFile(uintptr(fd), "..")
		parent, err := dir.Stat()
		if err != nil || os.SameFile(info, parent) {
			return false, err
		}
		info = parent
	}
}
