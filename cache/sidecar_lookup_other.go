//go:build !darwin && !linux

package cache

import "os"

func inspectSidecarEntry(dir, leaf string) (bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	_, err = root.Lstat(leaf)
	return true, err
}
