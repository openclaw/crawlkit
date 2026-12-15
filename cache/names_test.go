package cache

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSnapshotFilePreservesLiteralNames(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.db")
	now := func() time.Time { return time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC) }
	names := []string{"archive.db", " archive.db", "日本語.db"}
	if runtime.GOOS != "windows" {
		names = append(names, "archive.db ", "  ")
	}
	snapshots := make(map[string]string)
	for _, name := range names {
		if err := os.WriteFile(source, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		snap, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: filepath.Join(dir, "cache"), Name: name, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if want := now().Format("20060102T150405Z") + "-" + name; filepath.Base(snap.Path) != want {
			t.Errorf("snapshot filename = %q, want %q", filepath.Base(snap.Path), want)
		}
		snapshots[name] = snap.Path
	}
	for name, path := range snapshots {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != name {
			t.Errorf("snapshot %q overwritten: %q", name, body)
		}
	}
}

func TestSnapshotFileRejectsNonBasenames(t *testing.T) {
	for _, name := range []string{".", "..", filepath.Join("nested", "archive.db"), filepath.Join("..", "archive.db"), filepath.Join("..", "..", "..", "escape.db")} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "source.db")
			if err := os.WriteFile(source, []byte("captured"), 0o600); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(dir, "escape.db")
			if err := os.WriteFile(outside, []byte("preserved"), 0o600); err != nil {
				t.Fatal(err)
			}
			cacheDir := filepath.Join(dir, "cache")
			_, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: cacheDir, Name: name})
			if err == nil || !strings.Contains(err.Error(), "snapshot name must be a file name") {
				t.Errorf("expected name validation error, got %v", err)
			}
			body, err := os.ReadFile(outside)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != "preserved" {
				t.Errorf("outside file overwritten: %q", body)
			}
			entries, err := os.ReadDir(cacheDir)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("invalid name left cache files: %v", entries)
			}
		})
	}
}

func cacheDirectoryThroughParent(t *testing.T) (spelled, selected, neighbor string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX parent component after a symlink")
	}
	root := t.TempDir()
	selected = filepath.Join(root, "physical", "cache")
	neighbor = filepath.Join(root, "cache")
	child := filepath.Join(root, "physical", "child")
	for _, path := range []string{child, selected, neighbor} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	return link + "/../cache", selected, neighbor
}

func TestSnapshotFileUsesSelectedDirectory(t *testing.T) {
	spelled, selected, neighbor := cacheDirectoryThroughParent(t)
	source := filepath.Join(t.TempDir(), "input")
	writeFile(t, source, "captured")
	snap, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: spelled})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(selected, filepath.Base(snap.Path))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("snapshot missing from selected directory: %v", err)
	}
	reported, err := os.Stat(snap.Path)
	if err != nil || !os.SameFile(info, reported) {
		t.Fatalf("returned path does not identify the capture: %v", err)
	}
	assertEmptyDir(t, neighbor)
}

func TestLongCaptureNamesDoNotLimitStaging(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.db")
	writeFile(t, source, "main")
	writeFile(t, source+"-wal", "wal")
	name := strings.Repeat("x", 249)
	probe := filepath.Join(dir, name+"-wal")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Skipf("filesystem does not support this fixture's final name: %v", err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	t.Run("sqlite", func(t *testing.T) {
		s, err := SnapshotSQLite(SQLiteSnapshotOptions{
			SourcePath: source, DestinationDir: dir, Name: name,
		})
		if err != nil || len(s.Files) != 2 {
			t.Fatalf("long SQLite bundle: %v, %v", s.Files, err)
		}
	})
	t.Run("file", func(t *testing.T) {
		s, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: dir, Name: name[:232]})
		if err != nil || len(filepath.Base(s.Path)) != 249 {
			t.Fatalf("long file capture: %q, %v", s.Path, err)
		}
	})
}

func TestSQLiteMainOnlyAtFilenameLimit(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("x", 255)
	source := filepath.Join(dir, name)
	if err := os.WriteFile(source, []byte("main"), 0o600); err != nil {
		t.Skipf("filesystem does not support a 255-byte name: %v", err)
	}
	dest := t.TempDir()
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if err := os.Chmod(dir, 0o100); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if err := os.Chmod(dest, 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dest, 0o700) })
	}
	for range 2 {
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dest})
		if (err != nil && !strings.Contains(err.Error(), "committed")) || len(snap.Files) != 1 || snap.SizeBytes != 4 {
			t.Fatalf("main-only capture = %+v, %v", snap, err)
		}
	}
}
