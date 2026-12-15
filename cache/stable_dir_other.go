//go:build !windows

package cache

import "os"

func makeStableDir(parent string) (string, error) {
	// Let MkdirTemp traverse the caller's literal path, including all
	// intermediate directories, before deriving any names for children.
	dir, err := os.MkdirTemp(parent, "crawlkit-stable-")
	if err != nil {
		return "", err
	}
	// MkdirTemp applies the process umask, including to the owner bits.
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.Remove(dir)
			return "", err
		}
	}
	return dir, nil
}
