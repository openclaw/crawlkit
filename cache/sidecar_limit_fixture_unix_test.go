//go:build darwin || linux

package cache

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func componentLimitForTest(t *testing.T, dir string) int64 {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return localNameLimit(int(f.Fd()))
}

func mainOnlyFixtureDirs(t *testing.T) (string, string) {
	t.Helper()
	src, dest := t.TempDir(), t.TempDir()
	if componentLimitForTest(t, src) > 0 {
		return src, dest
	}
	name := strings.Repeat("x", 255)
	// First exercise the real default volume. When it can represent both
	// names, the positive test runs here without any length inference.
	if _, err := os.Lstat(filepath.Join(src, name+"-wal")); errors.Is(err, os.ErrNotExist) {
		return src, dest
	} else if !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Fatalf("optional name probe: %v", err)
	}
	for {
		err := os.WriteFile(filepath.Join(src, name), []byte("fresh"), 0o600)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.ENAMETOOLONG) || len(name) == 1 {
			t.Fatal(err)
		}
		name = name[1:]
	}
	target := filepath.Join(dest, name)
	writeFile(t, target, "old")
	short := filepath.Join(src, "input")
	writeFile(t, short, "new")
	for _, f := range []struct{ source, name string }{
		{filepath.Join(src, name), "fresh-copy"}, {short, name},
	} {
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: f.source, DestinationDir: dest, Name: f.name})
		if !errors.Is(err, syscall.ENAMETOOLONG) || snap.Path != "" || len(snap.Files) != 0 {
			t.Fatalf("unqualified volume capture = %+v, %v", snap, err)
		}
		old, err := os.ReadFile(target)
		if err != nil || string(old) != "old" {
			t.Fatalf("changed previous main: %q, %v", old, err)
		}
		entries, err := os.ReadDir(dest)
		if err != nil || len(entries) != 1 || entries[0].Name() != name {
			t.Fatalf("unexpected destination entries: %v, %v", entries, err)
		}
	}
	// Still run all success assertions, including named-only directories,
	// on a local temporary filesystem with an independently reported limit.
	base := "/dev/shm"
	if runtime.GOOS == "darwin" {
		base = "/private/tmp"
	}
	root, err := os.MkdirTemp(base, "crawlkit-name-limit-")
	if err != nil {
		t.Fatalf("create local component-limit fixture: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	if componentLimitForTest(t, root) <= 0 {
		t.Fatalf("positive component-limit fixture requires a qualified local volume at %s", base)
	}
	src, dest = filepath.Join(root, "source"), filepath.Join(root, "destination")
	for _, dir := range []string{src, dest} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return src, dest
}
