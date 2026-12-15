//go:build unix

package remote

import "golang.org/x/sys/unix"

// O_NONBLOCK lets us inspect an opened FIFO without waiting for a writer.
// Regular files retain normal read semantics.
const preservationReadFlags = unix.O_NONBLOCK
