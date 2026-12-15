package cache

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSnapshotFileUsesDirectoryAfterClock(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent traversal")
	}
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	for _, dir := range []string{first + "/nested/child", first + "/nested/cache", second + "/foo", second + "/cache", second + "/nested/cache"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("nested/child", first+"/foo"); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "input")
	writeFile(t, source, "captured")
	t.Chdir(first)
	snap, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: "foo/../cache", Now: func() time.Time {
		t.Chdir(second)
		return time.Unix(0, 0)
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join("cache", "19700101T000000Z-input")
	if snap.Path != want {
		t.Fatalf("reported %q, want %q", snap.Path, want)
	}
	if got, err := os.ReadFile(want); err != nil || string(got) != "captured" {
		t.Fatalf("capture after clock: %q, %v", got, err)
	}
	assertEmptyDir(t, filepath.Join(first, "nested/cache"))
	assertEmptyDir(t, filepath.Join(second, "nested/cache"))
}

func TestSnapshotFileThroughShortAliasOfDeepDirectory(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin 1024-byte pathname limit")
	}
	base, deep, short := deepCaptureDirectory(t)
	for _, shape := range []string{"short-alias", "long-clean-lookup"} {
		t.Run(shape, func(t *testing.T) {
			dir := short + "/child/../dest"
			if shape == "long-clean-lookup" {
				// The short and clean directories are identical, but appending the
				// filename to the absolute link target exceeds the kernel limit.
				if err := os.Symlink(filepath.Join(deep, "dest"), filepath.Join(base, "cache")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("dest", filepath.Join(deep, "cache")); err != nil {
					t.Fatal(err)
				}
				// Clean "hop/../cache" to the cache link under base.
				if err := os.Symlink(filepath.Join("short", "child"), filepath.Join(base, "hop")); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(base, "hop") + "/../cache"
			}
			source := filepath.Join(base, "input")
			writeFile(t, source, "captured")
			snap, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: dir, Name: "readable-capture"})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(snap.Path); err != nil || string(got) != "captured" {
				t.Fatalf("read capture through returned path: %q, %v", got, err)
			}
			entries, err := os.ReadDir(short + "/dest")
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(snap.Path) {
				t.Fatalf("destination entries: %v, %v", entries, err)
			}
			if err := os.Remove(snap.Path); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func deepCaptureDirectory(t *testing.T) (string, string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deep := base
	for len(deep) < 850 {
		deep = filepath.Join(deep, strings.Repeat("d", 90))
	}
	deep = filepath.Join(deep, strings.Repeat("e", 996-len(deep)-1))
	for _, name := range []string{"child", "dest"} {
		if err := os.MkdirAll(filepath.Join(deep, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	short := filepath.Join(base, "short")
	relative, err := filepath.Rel(base, deep)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(relative, short); err != nil {
		t.Fatal(err)
	}
	return base, deep, short
}

func TestSnapshotFileRetainsUsableRelativeSpelling(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent traversal")
	}
	base := t.TempDir()
	actual := filepath.Join(base, "actual")
	for _, name := range []string{"child", "cache"} {
		if err := os.MkdirAll(filepath.Join(actual, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(actual, filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	writeFile(t, "input", "captured")
	snap, err := SnapshotFile(SnapshotOptions{SourcePath: "input", CacheDir: "alias/child/../cache"})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel("alias/cache", snap.Path)
	if err != nil || rel != filepath.Base(snap.Path) {
		t.Fatalf("relative capture name: %q, %v", rel, err)
	}
	if got, err := os.ReadFile(snap.Path); err != nil || string(got) != "captured" {
		t.Fatalf("read relative capture: %q, %v", got, err)
	}
}

func TestSnapshotFileReturnsItsOwnDirectoryEntry(t *testing.T) {
	spelled, selected, neighbor := cacheDirectoryThroughParent(t)
	source := filepath.Join(t.TempDir(), "input")
	writeFile(t, source, "captured")
	leaf := "19700101T000000Z-input"
	capture := filepath.Join(selected, leaf)
	other := filepath.Join(neighbor, leaf)
	if err := os.Symlink(capture, other); err != nil {
		t.Fatal(err)
	}
	snap, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: spelled, Now: func() time.Time { return time.Unix(0, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(snap.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(capture); !os.IsNotExist(err) {
		t.Fatalf("capture remains after removing its reported path: %v", err)
	}
	if got, err := os.Readlink(other); err != nil || got != capture {
		t.Fatalf("neighbor link changed: %q, %v", got, err)
	}
}
