package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"golang.org/x/sys/unix"
)

func TestStoredEntryNameWithoutDirectoryRead(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "Archive")
	writeFile(t, old, "old")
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
		if stored, ok := pathjoin.StoredEntryName(path); !ok || stored != name {
			t.Errorf("stored name for %q = %q, %t", name, stored, ok)
		}
	}
}

func TestSnapshotSQLiteThroughIndependentHardLinkToDirectorySymlink(t *testing.T) {
	for _, role := range []string{"", "-wal", "-shm"} {
		t.Run("db"+role, func(t *testing.T) {
			sourceDir, dest := t.TempDir(), t.TempDir()
			writeFile(t, filepath.Join(sourceDir, "input"), "original")
			prior := filepath.Join(dest, "db"+role)
			if err := os.Symlink(sourceDir, prior); err != nil {
				t.Fatal(err)
			}
			access := filepath.Join(dest, "access")
			if err := unix.Linkat(unix.AT_FDCWD, prior, unix.AT_FDCWD, access, 0); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(access)
			if err != nil || before.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("expected a hard link to the symlink: %v", err)
			}
			input := filepath.Join(access, "input")
			snapshot, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: input, DestinationDir: dest, Name: "db"})
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.Path != filepath.Join(dest, "db") || len(snapshot.Files) != 1 || snapshot.Files[0] != snapshot.Path {
				t.Fatalf("unexpected captured files: %v", snapshot)
			}
			for _, name := range []string{snapshot.Path, input} {
				if data, err := os.ReadFile(name); err != nil || string(data) != "original" {
					t.Fatalf("read %q: %q, %v", name, data, err)
				}
			}
			after, err := os.Lstat(access)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("source access link changed: %v", err)
			}
			entries, err := os.ReadDir(dest)
			if err != nil || len(entries) != 2 {
				t.Fatalf("unexpected destination entries: %v, %v", entries, err)
			}
		})
	}
}

func TestSnapshotSQLitePreservesLaterSourceLink(t *testing.T) {
	sourceDir, dest := t.TempDir(), t.TempDir()
	data := filepath.Join(dest, "real")
	writeFile(t, data, "original")
	prior := filepath.Join(dest, "db-wal")
	if err := os.Symlink("real", prior); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(sourceDir, "input")
	if err := unix.Linkat(unix.AT_FDCWD, prior, unix.AT_FDCWD, source, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prior, filepath.Join(sourceDir, "real")); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(prior)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dest, Name: "db"})
	if err == nil || snapshot.Path != "" {
		t.Fatalf("expected refusal for a destination used later in the source path: %v, %v", snapshot, err)
	}
	after, err := os.Lstat(prior)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("old directory entry changed: %v", err)
	}
	if got, err := os.ReadFile(source); err != nil || string(got) != "original" {
		t.Fatalf("reopen input: %q, %v", got, err)
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 2 {
		t.Fatalf("refused capture left unexpected entries: %v, %v", entries, err)
	}
}

func TestSnapshotSQLiteMatchesFoldedDirectoryLinkEntries(t *testing.T) {
	for _, tc := range []struct {
		lookup string
		used   bool
	}{{"ACCESS", false}, {"DB-WAL", true}} {
		t.Run(tc.lookup, func(t *testing.T) {
			sourceDir, dest := t.TempDir(), t.TempDir()
			writeFile(t, filepath.Join(sourceDir, "input"), "original")
			prior := filepath.Join(dest, "db-wal")
			if err := os.Symlink(sourceDir, prior); err != nil {
				t.Fatal(err)
			}
			access := filepath.Join(dest, "access")
			if err := unix.Linkat(unix.AT_FDCWD, prior, unix.AT_FDCWD, access, 0); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(dest, tc.lookup, "input")
			_, lookupErr := os.Stat(source)
			if lookupErr != nil && !os.IsNotExist(lookupErr) {
				t.Fatal(lookupErr)
			}
			snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dest, Name: "db"})
			switch {
			case lookupErr != nil:
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing source lookup returned %v", err)
				}
			case tc.used:
				if err == nil || !strings.Contains(err.Error(), "would replace directory link") {
					t.Fatalf("expected a used directory link refusal: %v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(snap.Path); err != nil || string(data) != "original" {
					t.Fatalf("reopen capture: %q, %v", data, err)
				}
			}
			if _, err := os.Readlink(access); err != nil {
				t.Fatalf("independent source link changed: %v", err)
			}
			if lookupErr != nil || tc.used {
				if _, err := os.Readlink(prior); err != nil {
					t.Fatalf("refusal removed original link: %v", err)
				}
			} else if _, err := os.Lstat(prior); !os.IsNotExist(err) {
				t.Fatalf("stale output link: %v", err)
			}
		})
	}
}
