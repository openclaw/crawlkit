package pathjoin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoredEntryNameWindows(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "Archive")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(dir, "Second")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Archive", "Second"} {
		if got, ok := StoredEntryName(filepath.Join(dir, name)); !ok || got != name {
			t.Errorf("stored name for %q = %q, %v", name, got, ok)
		}
	}
	for _, pattern := range []string{"Arch*", "Ar?hi?e"} {
		if got, ok := StoredEntryName(filepath.Join(dir, pattern)); ok {
			t.Errorf("wildcard %q matched %q", pattern, got)
		}
	}
}
