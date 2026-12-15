//go:build !darwin && !linux && !windows

package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestPortableMaximumMainCaptureAndReplacement(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Find the local component boundary through the directory handle.
	fits := func(n int) bool {
		t.Helper()
		leaf := strings.Repeat("x", n)
		f, err := root.OpenFile(leaf, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, syscall.ENAMETOOLONG) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := root.Remove(leaf); err != nil {
			t.Fatal(err)
		}
		return true
	}
	low, high := 1, 256
	for fits(high) {
		low, high = high, high*2
		if high > 1<<16 {
			t.Fatal("could not determine a component boundary")
		}
	}
	for low+1 < high {
		mid := low + (high-low)/2
		if fits(mid) {
			low = mid
		} else {
			high = mid
		}
	}
	name := strings.Repeat("x", low)
	source, target := filepath.Join(src, name), filepath.Join(dst, name)
	capture := func() (SQLiteSnapshot, error) {
		return SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dst})
	}
	read := func(want string) {
		t.Helper()
		b, err := os.ReadFile(target)
		if err != nil || string(b) != want {
			t.Fatalf("published = %q, %v", b, err)
		}
		entries, err := os.ReadDir(dst)
		if err != nil || len(entries) != 1 || entries[0].Name() != name {
			t.Fatalf("destination entries = %v, %v", entries, err)
		}
	}
	for _, value := range []string{"first", "replacement"} {
		writeFile(t, source, value)
		got, err := capture()
		if err != nil || len(got.Files) != 1 || got.Files[0] != target || got.SizeBytes != int64(len(value)) {
			t.Fatalf("capture = %+v, %v", got, err)
		}
		read(value)
	}
	writeFile(t, filepath.Join(src, "unrelated"), "leave alone")
	writeFile(t, source, "new")
	_, lookup := root.Lstat(name + "-wal")
	_, err = capture()
	switch {
	case errors.Is(lookup, syscall.ENAMETOOLONG):
		if err == nil {
			t.Fatal("accepted ambiguous optional sidecar")
		}
		read("replacement")
	case errors.Is(lookup, os.ErrNotExist):
		if err != nil {
			t.Fatal(err)
		}
		read("new")
	default:
		t.Fatalf("unexpected optional leaf lookup: %v", lookup)
	}
}
