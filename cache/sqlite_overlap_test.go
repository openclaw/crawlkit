package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotSQLiteRejectsCrossRoleEntries(t *testing.T) {
	for _, suffix := range []string{"-wal", "-shm"} {
		for _, tc := range []struct {
			label, source, target string
			sidecar               bool
		}{
			{"source-is-target-sidecar", "copy.db" + suffix, "copy.db", false},
			{"target-is-source-sidecar", "copy.db", "copy.db" + suffix, true},
			{"target-is-absent-source-sidecar", "copy.db", "copy.db" + suffix, false},
		} {
			t.Run(suffix[1:]+"/"+tc.label, func(t *testing.T) {
				dir := t.TempDir()
				want := map[string]string{tc.source: "source bytes"}
				if tc.label == "source-is-target-sidecar" {
					want[tc.target] = "previous destination"
				}
				if tc.sidecar {
					want[tc.source+suffix] = "source sidecar"
				}
				before := make(map[string]os.FileInfo)
				for leaf, value := range want {
					path := filepath.Join(dir, leaf)
					writeFile(t, path, value)
					info, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					before[leaf] = info
				}
				_, err := SnapshotSQLite(SQLiteSnapshotOptions{
					SourcePath: filepath.Join(dir, tc.source), DestinationDir: dir, Name: tc.target,
				})
				if err == nil {
					t.Fatalf("accepted overlapping source %q, destination %q", tc.source, tc.target)
				}
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != len(want) {
					t.Fatalf("remaining entries: %v, %v", entries, err)
				}
				for leaf, value := range want {
					path := filepath.Join(dir, leaf)
					info, err := os.Stat(path)
					if err != nil || !os.SameFile(before[leaf], info) {
						t.Fatalf("replaced %s: %v", leaf, err)
					}
					data, err := os.ReadFile(path)
					if err != nil || string(data) != value {
						t.Fatalf("changed %s: %q, %v", leaf, data, err)
					}
				}
			})
		}
	}
}

func TestSnapshotSQLiteCanReplaceIndependentHardlinkToSource(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "input.db")
	writeFile(t, source, "source bytes")
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, filepath.Join(dir, "copy.db-wal")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dir, Name: "copy.db"})
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(source)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("independent source entry changed: %v", err)
	}
	data, err := os.ReadFile(snap.Path)
	if err != nil || string(data) != "source bytes" {
		t.Fatalf("capture = %q, %v", data, err)
	}
}

func TestSnapshotSQLitePreservesSymlinkedSourceSidecar(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "copy.db-wal")
	writeFile(t, original, "source bytes")
	source := filepath.Join(dir, "input")
	if err := os.Symlink(filepath.Base(original), source); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dir, Name: "copy.db"})
	if err == nil {
		t.Fatal("accepted capture that removes the target of the source link")
	}
	data, err := os.ReadFile(source)
	if err != nil || string(data) != "source bytes" {
		t.Fatalf("source link no longer reads its file: %q, %v", data, err)
	}
}

func TestSnapshotSQLitePreservesSourceUnderStoredSpelling(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "COPY.DB-WAL")
	writeFile(t, source, "source bytes")
	if _, err := os.Stat(filepath.Join(dir, "copy.db-wal")); os.IsNotExist(err) {
		t.Skip("distinct names on this filesystem")
	} else if err != nil {
		t.Fatal(err)
	}
	_, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dir, Name: "copy.db"})
	if err == nil {
		t.Fatal("accepted a destination sidecar selecting the source")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "COPY.DB-WAL" {
		t.Fatalf("remaining entries: %v, %v", entries, err)
	}
}

func TestSnapshotSQLiteDoesNotInstallAnAliasedSourceSidecar(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "Input.db")
	writeFile(t, source, "source")
	if _, err := os.Stat(filepath.Join(dir, "input.db")); os.IsNotExist(err) {
		t.Skip("distinct names on this filesystem")
	} else if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-WAL", "-SHM"} {
		_, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dir, Name: "input.db" + suffix})
		if err == nil {
			t.Fatalf("installed an alias of an absent source sidecar: %s", suffix)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "Input.db" {
		t.Fatalf("remaining entries: %v, %v", entries, err)
	}
}
