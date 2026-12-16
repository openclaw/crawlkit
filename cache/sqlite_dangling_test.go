package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotSQLitePreservesDanglingInputSidecars(t *testing.T) {
	for _, tc := range []struct {
		label, inputSuffix, output string
		publish                    bool
	}{
		{"future-main", "-wal", "copy.db", false},
		{"future-wal", "-shm", "copy.db-wal", false},
		{"unrelated", "-wal", "unused", true},
		{"absent-output-shm", "-wal", "copy.db-shm", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			root := t.TempDir()
			srcDir, dst := filepath.Join(root, "source"), filepath.Join(root, "destination")
			for _, dir := range []string{srcDir, dst} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			source := filepath.Join(srcDir, "input")
			writeFile(t, source, "database")
			if tc.inputSuffix == "-shm" {
				writeFile(t, source+"-wal", "input wal")
			}
			if err := os.Symlink(filepath.Join("..", "destination", tc.output), filepath.Join(srcDir, "next")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if err := os.Symlink("next", source+tc.inputSuffix); err != nil {
				t.Fatal(err)
			}
			_, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dst, Name: "copy.db"})
			if (err == nil) != tc.publish {
				t.Fatalf("publication = %v, want success %v", err, tc.publish)
			}
			if _, err := os.Stat(source + tc.inputSuffix); !os.IsNotExist(err) {
				t.Fatalf("dangling source sidecar became readable: %v", err)
			}
			if text, err := os.Readlink(source + tc.inputSuffix); err != nil || text != "next" {
				t.Fatalf("sidecar link changed: %q, %v", text, err)
			}
			if tc.publish {
				data, err := os.ReadFile(filepath.Join(dst, "copy.db"))
				if err != nil || string(data) != "database" {
					t.Fatalf("published main = %q, %v", data, err)
				}
			} else {
				assertEmptyDir(t, dst)
			}
		})
	}
}

func TestSnapshotSQLiteKeepsDanglingLinksThroughPriorDestination(t *testing.T) {
	for _, leaf := range []string{"copy.db", "copy.db-wal"} {
		t.Run(leaf, func(t *testing.T) {
			src, dst := t.TempDir(), t.TempDir()
			source := filepath.Join(src, "input")
			writeFile(t, source, "database bytes")
			input := source + "-shm"
			if leaf != "copy.db" {
				writeFile(t, source+"-wal", "wal bytes")
			}
			old := filepath.Join(dst, leaf)
			if err := os.Symlink("missing", old); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if err := os.Symlink(old, input); err != nil {
				t.Fatal(err)
			}
			_, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dst, Name: "copy.db"})
			if err == nil {
				t.Fatal("accepted a replacement that makes a dangling source sidecar readable")
			}
			if _, err := os.Stat(input); !os.IsNotExist(err) {
				t.Fatalf("sidecar became readable: %v", err)
			}
			if got, err := os.Readlink(old); err != nil || got != "missing" {
				t.Fatalf("old link: %q, %v", got, err)
			}
			if entries, err := os.ReadDir(dst); err != nil || len(entries) != 1 {
				t.Fatalf("old destination: %v, %v", entries, err)
			}
		})
	}
}
