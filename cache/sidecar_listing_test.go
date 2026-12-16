package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListedSidecarRequiresCompleteDirectory(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	writeFile(t, filepath.Join(dir, "main"), "db")
	stage := filepath.Join(dir, ".sqlite-snapshot-stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if !onlyMainAndStage(root, "main-wal", stage) || !onlyMainAndStage(root, "main-shm", stage) {
		t.Fatal("the main file and the verified stage are fully accounted for")
	}
	other := filepath.Join(t.TempDir(), filepath.Base(stage))
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if onlyMainAndStage(root, "main-wal", other) {
		t.Fatal("a directory with the same name is not the owned stage")
	}
	writeFile(t, filepath.Join(dir, "different-wal"), "existing")
	if onlyMainAndStage(root, "main-wal", stage) {
		t.Fatal("a third entry prevents a complete absence certificate")
	}
}
