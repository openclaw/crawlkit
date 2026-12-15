//go:build unix

package config

import "golang.org/x/sys/unix"

// Inspect a FIFO without waiting for a reader. Regular files are unaffected.
const configWriteFlags = unix.O_NONBLOCK

func checkFileSizeLimit(size int) error {
	var limit unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_FSIZE, &limit) == nil && uint64(size) > uint64(limit.Cur) {
		return unix.EFBIG
	}
	return nil
}
