package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSnapshotSQLiteThroughShortAliasOfDeepDirectory(t *testing.T) {
	base, _, short := deepCaptureDirectory(t)
	input := filepath.Join(base, "input")
	writeFile(t, input, "main")
	writeFile(t, input+"-wal", "sidecar")
	spelled := short + "/child/../dest"
	capture, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: input, DestinationDir: spelled, Name: "copy.db"})
	if err != nil {
		t.Fatal(err)
	}
	if len(capture.Files) != 2 || capture.Files[0] != capture.Path || capture.Files[1] != capture.Path+"-wal" {
		t.Fatalf("reported bundle entries: %+v", capture)
	}
	for i, want := range []string{"main", "sidecar"} {
		got, err := os.ReadFile(capture.Files[i])
		if err != nil || string(got) != want {
			t.Fatalf("read %q: %q, %v", capture.Files[i], got, err)
		}
	}
}

func TestSnapshotSQLiteReportsOneUsablePrefixForLongSidecars(t *testing.T) {
	base, deep, _ := deepCaptureDirectory(t)
	dest := filepath.Join(deep, "dest")
	clean := filepath.Join(base, "dest")
	if err := os.Symlink(dest, clean); err != nil {
		t.Fatal(err)
	}
	hop := filepath.Join(base, "hop")
	if err := os.Symlink(filepath.Join("short", "child"), hop); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(base, "input")
	writeFile(t, source, "main")
	writeFile(t, source+"-wal", "wal")
	name := strings.Repeat("n", 1021-len(dest)-1)
	result, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: hop + "/../dest", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(clean, name)); err != nil {
		t.Fatalf("short main lookup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(clean, name+"-wal")); !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Fatalf("expected sidecar pathname limit on the cleaned spelling: %v", err)
	}
	if len(result.Files) != 2 || result.Files[0] != result.Path || result.Files[1] != result.Path+"-wal" {
		t.Fatalf("inconsistent bundle prefix: %+v", result)
	}
	for i, want := range []string{"main", "wal"} {
		b, err := os.ReadFile(result.Files[i])
		if err != nil || string(b) != want {
			t.Fatalf("reported %q: %q, %v", result.Files[i], b, err)
		}
		if err := os.Remove(result.Files[i]); err != nil {
			t.Fatal(err)
		}
	}
	assertEmptyDir(t, filepath.Join(base, "short", "dest"))
}
