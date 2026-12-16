package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotSQLitePreservesDirectoryLinksUsedByCapture(t *testing.T) {
	for _, shape := range []string{"source", "destination", "nested-source-link", "unrelated"} {
		t.Run(shape, func(t *testing.T) {
			base := t.TempDir()
			sourceDir, dst := filepath.Join(base, "source"), filepath.Join(base, "destination")
			for _, dir := range []string{sourceDir, dst} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			source := filepath.Join(sourceDir, "input")
			writeFile(t, source, "database")
			name := "copy.db"
			writeFile(t, filepath.Join(dst, name), "prior")
			link := filepath.Join(dst, name+"-wal")
			dirTarget := sourceDir
			if shape == "destination" {
				dirTarget = "."
			}
			if err := os.Symlink(dirTarget, link); err != nil {
				t.Skipf("directory links unavailable: %v", err)
			}
			destination := dst
			switch shape {
			case "source":
				source = filepath.Join(link, "input")
			case "nested-source-link":
				source = filepath.Join(base, "redirect")
				if err := os.Symlink(filepath.Join(link, "input"), source); err != nil {
					t.Fatal(err)
				}
			case "destination":
				destination = link
			}
			snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: destination, Name: name})
			if shape == "unrelated" {
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(snap.Path)
				if err != nil || string(got) != "database" {
					t.Fatalf("published capture: %q, %v", got, err)
				}
				if _, err := os.Lstat(link); !os.IsNotExist(err) {
					t.Fatalf("stale destination link: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("removed a directory link used by the capture")
			}
			if got, err := os.Readlink(link); err != nil || got != dirTarget {
				t.Fatalf("directory link: %q, %v", got, err)
			}
			if data, err := os.ReadFile(source); err != nil || string(data) != "database" {
				t.Fatalf("source: %q, %v", data, err)
			}
			if data, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(data) != "prior" {
				t.Fatalf("old destination: %q, %v", data, err)
			}
			if entries, err := os.ReadDir(dst); err != nil || len(entries) != 2 {
				t.Fatalf("remaining entries: %v, %v", entries, err)
			}
		})
	}
}
