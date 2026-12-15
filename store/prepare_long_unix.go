//go:build darwin || linux

package store

import (
	"crypto/rand"
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const dbPathFD = unix.AT_FDCWD

// Select the directory using the original path, including any symlink before
// "..". Operate on short names relative to that directory until publication.
func prepareLongDBFile(dir, leaf string, publish dbPublisher, _ error) error {
	fd, err := unix.Open(dir, dbSearchFlag|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open sqlite directory", Path: dir, Err: err}
	}
	defer unix.Close(fd)

	prefix := ".db-"
	if strings.HasPrefix(leaf, ".") {
		prefix = "_db-"
	}
	for range 10000 {
		temp := prefix + rand.Text()[:9]
		child, err := unix.Openat(fd, temp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return &os.PathError{Op: "prepare sqlite db", Path: temp, Err: err}
		}
		return finishDBFile(os.NewFile(uintptr(child), temp), fd, leaf, publish, func(name string) error {
			return unix.Unlinkat(fd, name, 0)
		})
	}
	return errors.New("could not select a temporary database filename")
}

func linkDBFile(dirFD int, temp, path string) error {
	if err := unix.Linkat(dirFD, temp, dirFD, path, 0); err != nil {
		return &os.LinkError{Op: "link", Old: temp, New: path, Err: err}
	}
	return nil
}
