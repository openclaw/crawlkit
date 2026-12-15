package store

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishDBFile(temp, path string) (consumed bool, err error) {
	err = unix.RenamexNp(temp, path, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) {
		return false, os.Link(temp, path)
	}
	return err == nil, err
}
