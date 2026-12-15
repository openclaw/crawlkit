//go:build !windows

package store

import "path/filepath"

func physicalDBPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
