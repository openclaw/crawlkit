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

func TestSnapshotSQLitePreservesAnExistingSidecarBeyondPathLimit(t *testing.T) {
	_, deep, short := deepCaptureDirectory(t)
	dir := filepath.Join(deep, "dest")
	name := strings.Repeat("n", 1021-len(dir)-1)
	long := filepath.Join(dir, name)
	usable := filepath.Join(short, "dest", name)
	writeFile(t, usable, "database")
	dest := t.TempDir()
	opts := SQLiteSnapshotOptions{SourcePath: long, DestinationDir: dest, Name: "copy"}
	snapshot, err := SnapshotSQLite(opts)
	if err != nil || len(snapshot.Files) != 1 {
		t.Fatalf("capture with absent sidecars: %+v, %v", snapshot, err)
	}
	writeFile(t, usable+"-wal", "wal")
	if _, err := os.Stat(long + "-wal"); !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Fatalf("expected the full sidecar pathname to exceed the native limit: %v", err)
	}
	writeFile(t, snapshot.Path, "prior")
	if got, err := SnapshotSQLite(opts); !errors.Is(err, syscall.ENAMETOOLONG) || got.Path != "" {
		t.Fatalf("capture with an inaccessible existing sidecar: %+v, %v", got, err)
	}
	for path, want := range map[string]string{snapshot.Path: "prior", usable: "database", usable + "-wal": "wal"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("read %q: %q, %v", path, data, err)
		}
	}
	if err := os.Remove(snapshot.Path); err != nil {
		t.Fatal(err)
	}
	assertEmptyDir(t, dest)
}

func TestStableCopyThroughShortAliasOfDeepDirectory(t *testing.T) {
	base, _, short := deepCaptureDirectory(t)
	src := filepath.Join(base, "source")
	writeFile(t, src, "before")
	dir := short + "/child/../dest"
	path, cleanup, err := CopyStable(t.Context(), src, StableOptions{TempDir: dir,
		afterCopy: func(attempt int) {
			if attempt == 1 {
				writeFile(t, src, "after retry")
			}
		},
	})
	defer cleanup()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "after retry" {
		t.Fatalf("copy = %q, %v", got, err)
	}
	cleanup()
	assertEmptyDir(t, dir)
}

func stableDeepDirectory(t *testing.T) (string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := base
	for len(cwd) < 800 {
		cwd = filepath.Join(cwd, strings.Repeat("d", 80))
	}
	cwd = filepath.Join(cwd, strings.Repeat("e", 900-len(cwd)-1))
	if err := os.MkdirAll(filepath.Join(cwd, "copies"), 0o700); err != nil {
		t.Fatal(err)
	}
	return base, cwd
}

func TestStableCopyWithLongMemberFromDeepWorkingDirectory(t *testing.T) {
	base, cwd := stableDeepDirectory(t)
	t.Chdir(cwd)
	name := strings.Repeat("s", 160)
	writeFile(t, name, "saved")
	path, cleanup, err := CopyStable(t.Context(), name, StableOptions{TempDir: "copies"})
	defer cleanup()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "saved" {
		t.Fatalf("reopen = %q, %v", data, err)
	}
	t.Chdir(base)
	cleanup()
	assertEmptyDir(t, filepath.Join(cwd, "copies"))
}

func TestStableCopyKeepsShortAbsoluteAliasAfterChdir(t *testing.T) {
	base, deep := stableDeepDirectory(t)
	relative, err := filepath.Rel(base, deep)
	if err != nil {
		t.Fatal(err)
	}
	short := filepath.Join(base, "short")
	if err := os.Symlink(relative, short); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	name := strings.Repeat("s", 160)
	writeFile(t, name, "bytes")
	path, cleanup, err := CopyStable(t.Context(), name, StableOptions{TempDir: filepath.Join(filepath.Base(short), "copies")})
	defer cleanup()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "bytes" {
		t.Fatalf("reopen after chdir = %q, %v", data, err)
	}
	cleanup()
	assertEmptyDir(t, filepath.Join(short, "copies"))
}
