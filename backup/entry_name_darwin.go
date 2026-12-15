package backup

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// APFS compares names per volume. When an inode has multiple links and the
// caller used an unlisted spelling, compare it with the listed names in an
// empty private directory on the same volume.
func resolveLinkedSpelling(dir, leaf string, matches []string, repo string) (name string, err error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return "", err
	}
	if unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" {
		return "", nil
	}
	// A retained entry can be named in a directory that permits no writes.
	// Use only scratch whose actual APFS volume matches the source directory.
	var stage string
	var failures error
	for _, base := range []string{repo, os.TempDir(), dir} {
		var volume unix.Statfs_t
		if err := unix.Statfs(base, &volume); err != nil || volume.Fsid != fs.Fsid {
			continue
		}
		stage, err = os.MkdirTemp(base, ".backup-names-")
		if err == nil {
			break
		}
		failures = errors.Join(failures, err)
	}
	if stage == "" {
		return "", failures
	}
	defer func() { err = errors.Join(err, os.Remove(stage)) }()
	var actual unix.Statfs_t
	if err := unix.Statfs(stage, &actual); err != nil || actual.Fsid != fs.Fsid {
		return "", err
	}
	// MkdirTemp honors the process umask, including when it masks owner access.
	if err := os.Chmod(stage, 0700); err != nil {
		return "", err
	}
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
