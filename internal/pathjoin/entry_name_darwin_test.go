package pathjoin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoredEntryNameWithoutDirectoryRead(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "Archive")
	if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(old, filepath.Join(dir, "Alternative")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "Pointer")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	for _, name := range []string{"Archive", "Alternative", "Pointer"} {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(filepath.Join(dir, strings.ToLower(name))); err == nil {
			path = filepath.Join(dir, strings.ToLower(name))
		}
		if stored, ok := StoredEntryName(path); !ok || stored != name {
			t.Errorf("stored name for %q = %q, %t", name, stored, ok)
		}
	}
}
