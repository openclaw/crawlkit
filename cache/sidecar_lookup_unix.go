//go:build darwin || linux

package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Confirm absence using the leaf alone. ENAMETOOLONG on a full pathname
// can also describe a real sidecar reachable through a shorter prefix.
func absentLongSidecar(path string, lookupErr error, _ string) bool {
	if !errors.Is(lookupErr, unix.ENAMETOOLONG) {
		return false
	}
	dir, leaf := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	// A search descriptor does not require directory listing permission.
	fd, err := unix.Open(dir, directorySearchFlag|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err == unix.EINVAL || err == unix.ENOTSUP {
		fd, err = unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	var info unix.Stat_t
	err = unix.Fstatat(fd, leaf, &info, unix.AT_SYMLINK_NOFOLLOW)
	if err != unix.ENAMETOOLONG {
		return errors.Is(err, os.ErrNotExist)
	}
	return exceedsLocalNameLimit(fd, leaf)
}

// An overlong spelling is ambiguous if Unicode normalization or case folding
// could produce a shorter one. These pairs cover the all-ASCII multi-letter
// folds, including ff in ffi and ffl. Keep the table checked against x/text.
func unshortenableASCII(leaf string) bool {
	for i := range len(leaf) {
		if leaf[i] < ' ' || leaf[i] > '~' {
			return false
		}
	}
	lower := strings.ToLower(leaf)
	for _, pair := range []string{"ss", "ff", "fi", "fl", "st"} {
		if strings.Contains(lower, pair) {
			return false
		}
	}
	return true
}

func exceedsLocalNameLimit(fd int, leaf string) bool {
	limit := localNameLimit(fd)
	return limit > 0 && int64(len(leaf)) > limit && unshortenableASCII(leaf)
}
