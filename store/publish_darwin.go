package store

import (
	"errors"

	"golang.org/x/sys/unix"
)

const dbSearchFlag = unix.O_SEARCH

func publishDBFile(dirFD int, temp, path string) (consumed bool, err error) {
	err = unix.RenameatxNp(dirFD, temp, dirFD, path, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) {
		return false, linkDBFile(dirFD, temp, path)
	}
	return err == nil, err
}
