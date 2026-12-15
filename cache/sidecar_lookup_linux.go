package cache

import "golang.org/x/sys/unix"

const directorySearchFlag = unix.O_PATH

func localNameLimit(fd int) int64 {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return 0
	}
	switch uint32(fs.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.F2FS_SUPER_MAGIC:
		return int64(fs.Namelen)
	default:
		return 0
	}
}
