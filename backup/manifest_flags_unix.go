//go:build unix

package backup

import "golang.org/x/sys/unix"

// Open a manifest without waiting for a FIFO peer or acquiring a terminal.
const manifestReadFlags = unix.O_NONBLOCK | unix.O_NOCTTY
