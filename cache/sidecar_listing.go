package cache

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// A complete directory with only the literal main entry and the caller's
// verified staging directory cannot contain an independent WAL or SHM.
// An extra entry, an alias for the main, or a failed listing is ambiguous.
func onlyMainAndStage(root *os.Root, leaf, stage string) bool {
	main, ok := strings.CutSuffix(leaf, "-wal")
	if !ok {
		main, ok = strings.CutSuffix(leaf, "-shm")
	}
	if !ok || main == "" {
		return false
	}
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	for range 3 {
		entries, err := dir.ReadDir(1)
		if errors.Is(err, io.EOF) && len(entries) == 0 {
			return true
		}
		if err != nil || len(entries) != 1 {
			return false
		}
		entry := entries[0]
		if entry.Name() == main {
			continue
		}
		if stage == "" || entry.Name() != filepath.Base(stage) || !entry.IsDir() {
			return false
		}
		listed, err := entry.Info()
		if err != nil {
			return false
		}
		owned, err := os.Lstat(stage)
		if err != nil || !os.SameFile(listed, owned) {
			return false
		}
	}
	return false
}
