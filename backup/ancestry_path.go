//go:build !darwin && !linux

package backup

import (
	"os"
	"path/filepath"
)

func directoryHasAncestor(path string, wanted os.FileInfo) (bool, error) {
	dir, err := physicalAncestorPath(path)
	if err != nil {
		return false, err
	}
	for {
		info, err := os.Stat(dir)
		if err != nil || os.SameFile(wanted, info) {
			return err == nil, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}
