package store

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishDBFile(temp, path string) (consumed bool, err error) {
	err = unix.Renameat2(unix.AT_FDCWD, temp, unix.AT_FDCWD, path, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) {
		return false, os.Link(temp, path)
	}
	return err == nil, err
}
