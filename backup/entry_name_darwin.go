package backup

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// APFS compares names per volume. When an inode has multiple links and the
// caller used an unlisted spelling, compare it with the listed names in an
// empty private directory on the same volume.
func resolveLinkedSpelling(dir, leaf string, matches []string) (name string, err error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return "", err
	}
	if unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" {
		return "", nil
	}
	stage, err := os.MkdirTemp(dir, ".backup-names-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.Remove(stage)) }()
	root, err := os.OpenRoot(stage)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.Mkdir(leaf, 0700); err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, root.Remove(leaf)) }()
	for _, candidate := range matches {
		if _, err := root.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		if name != "" {
			return "", nil
		}
		name = candidate
	}
	return name, nil
}
