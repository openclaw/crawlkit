package cache

import "golang.org/x/sys/unix"

// Darwin defines O_SEARCH as O_EXEC | O_DIRECTORY in <sys/fcntl.h>.
const directorySearchFlag = 0x40000000

func localNameLimit(fd int) int64 {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return 0
	}
	switch unix.ByteSliceToString(fs.Fstypename[:]) {
	case "apfs", "hfs":
		// _PC_NAME_MAX from Darwin's sys/unistd.h.
		limit, err := unix.Fpathconf(fd, 4)
		if err == nil && limit > 0 {
			return int64(limit)
		}
		return 0
	default:
		return 0
	}
}
