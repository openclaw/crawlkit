package snapshot

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSidecarTreeFromReplacedWorkingDirectory(t *testing.T) {
	root, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "work")
	pack := filepath.Join(root, "pack")
	dest := filepath.Join(pack, "media")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	prior := filepath.Join(dest, "original")
	if err := os.WriteFile(prior, []byte("retained"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	if err := os.Remove(work); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "other"), []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}

	rows, err := SyncSidecarTree(t.Context(), SidecarTreeOptions{
		SourceDir: ".", RootDir: pack, TargetDir: "media",
		Prune: func(string) bool { return true },
	})
	if len(rows) != 0 || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("sidecar sync returned %d rows, error %v", len(rows), err)
	}
	if data, err := os.ReadFile(prior); err != nil || string(data) != "retained" {
		t.Errorf("previous sidecar changed: %q, %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "other")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("copied from replacement working directory: %v", err)
	}
}
