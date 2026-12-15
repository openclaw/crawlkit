//go:build unix

package config

import "golang.org/x/sys/unix"

// Inspect a FIFO without waiting for a reader. Regular files are unaffected.
const configWriteFlags = unix.O_NONBLOCK
