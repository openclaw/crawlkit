package pathjoin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirectorySelection(t *testing.T) {
	base := t.TempDir()
	ordinary := filepath.Join(base, "missing")
	if dir, err := ResolveDir(ordinary); err != nil || dir != ordinary {
		t.Fatalf("ordinary directory = %q, %v", dir, err)
	}
	if got := Under(ordinary, "", "child"); got != filepath.Join(ordinary, "child") {
		t.Fatalf("ordinary child = %q", got)
	}
	if filepath.Separator != '/' {
		t.Skip("POSIX directory selection")
	}
	child := filepath.Join(base, "real", "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	selected := link + "/.."
	dir, err := ResolveDir(selected)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(filepath.Dir(child))
	if err != nil || !os.SameFile(actual, want) {
		t.Fatalf("resolved %q to %q, %v", selected, dir, err)
	}
	if got := Under(selected+"//", "a", "b"); got != selected+"/a/b" {
		t.Fatalf("parent-bearing child = %q", got)
	}
	if _, err := ResolveDir(ordinary + "/.."); !os.IsNotExist(err) {
		t.Fatalf("missing ancestor: %v", err)
	}
	if err := os.Chmod(child, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(child, 0o700) })
	if _, err := os.Stat(selected); os.IsPermission(err) {
		if _, err := ResolveDir(selected); !os.IsPermission(err) {
			t.Fatalf("directory lookup: %v", err)
		}
	}
}

func TestAbsoluteDirFromSymlinkWorkingDirectory(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX working directory")
	}
	base := t.TempDir()
	actual := filepath.Join(base, "real")
	inner := filepath.Join(actual, "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(inner, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(alias)
	t.Setenv("PWD", alias)
	got, err := AbsoluteDir("..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	info, err := os.Stat(got)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(actual)
	if err != nil || !os.SameFile(info, want) {
		t.Fatalf("absolute parent %q differs from %q: %v", got, actual, err)
	}
}
