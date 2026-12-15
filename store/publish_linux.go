package store

import (
	"errors"

	"golang.org/x/sys/unix"
)

const dbSearchFlag = unix.O_PATH

func publishDBFile(dirFD int, temp, path string) (consumed bool, err error) {
	err = unix.Renameat2(dirFD, temp, dirFD, path, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) {
		return false, linkDBFile(dirFD, temp, path)
	}
	return err == nil, err
}
