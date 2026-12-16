//go:build !darwin && !linux && !windows

package cache

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// A long full path can still name an existing sidecar through a shorter prefix.
func absentLongSidecar(path string, lookupErr error, stage string) bool {
	if !errors.Is(lookupErr, syscall.ENAMETOOLONG) {
		return false
	}
	dir, leaf := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	_, err = root.Lstat(leaf)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return errors.Is(err, syscall.ENAMETOOLONG) && onlyMainAndStage(root, leaf, stage)
}
