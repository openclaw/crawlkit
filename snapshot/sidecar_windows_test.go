package snapshot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSidecarOverlapAtUNCShare(t *testing.T) {
	base := t.TempDir()
	source := `\\server\share\source`
	pack := `\\SERVER\SHARE\pack`
	target := filepath.Join(pack, "assets")
	// Give each accessible directory a real, distinct identity. Looking up
	// either spelling of the share root itself must be unnecessary.
	entries := make(map[string]os.FileInfo)
	for _, path := range []string{source, pack, target} {
		local := filepath.Join(base, filepath.Base(path))
		if err := os.Mkdir(local, 0o700); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(local)
		if err != nil {
			t.Fatal(err)
		}
		entries[path] = info
	}
	stat := func(path string) (os.FileInfo, error) {
		if info, ok := entries[path]; ok {
			return info, nil
		}
		return nil, os.ErrPermission
	}
	for _, pair := range [][2]string{{source, target}, {target, source}} {
		if overlap, err := pathsOverlap(pair[0], pair[1], stat); err != nil || overlap {
			t.Fatalf("disjoint UNC trees: overlap = %v, error = %v", overlap, err)
		}
	}
	if sameSidecarParent(`\\server\share\Work`, `\\SERVER\SHARE\work`) {
		t.Fatal("folded a directory name below the share")
	}
}
