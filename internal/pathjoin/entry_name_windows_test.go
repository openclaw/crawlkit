package pathjoin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestStoredEntryNameWindows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("a", 110), strings.Repeat("b", 110), strings.Repeat("c", 72))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "Archive")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := OpenMetadata(dir, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(dir, "Second")
	if flags&windows.FILE_SUPPORTS_HARD_LINKS != 0 {
		if err := os.Link(file, second); err != nil {
			t.Fatal(err)
		}
	} else if err := os.WriteFile(second, nil, 0o600); err != nil {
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
