//go:build darwin || linux

package cache

import "golang.org/x/sys/unix"

// fstatat resolves just the leaf. A search descriptor does not require
// directory-list permission. Older kernels may support only the read open.
func inspectSidecarEntry(dir, leaf string) (bool, error) {
	fd, err := unix.Open(dir, directorySearchFlag|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err == unix.EINVAL || err == unix.ENOTSUP {
		fd, err = unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	var info unix.Stat_t
	return true, unix.Fstatat(fd, leaf, &info, unix.AT_SYMLINK_NOFOLLOW)
}
