package cache

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCaptureThroughMetadataRestrictedAncestor(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[len(os.Args)-2] == "capture-access-child" {
		base := os.Args[len(os.Args)-1]
		guarded := filepath.Join(base, "guarded")
		if _, err := os.Lstat(guarded); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("fixture allowed ancestor metadata: %v", err)
		}
		source := filepath.Join(base, "input")
		for _, component := range []string{"ordinary", "alias"} {
			spelled := filepath.Join(guarded, component) + "/../dest"
			selected := filepath.Join(guarded, "dest")
			if component == "alias" {
				selected = filepath.Join(guarded, "physical", "dest")
			}
			bundle, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: spelled, Name: component + ".db"})
			if err != nil {
				t.Fatal(err)
			}
			path := bundle.Path
			got, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.Stat(filepath.Join(selected, filepath.Base(path)))
			if err != nil || !os.SameFile(got, want) {
				t.Fatalf("capture did not select %s: %s, %v", selected, path, err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "data" {
				t.Fatalf("read capture %s: %q, %v", path, data, err)
			}
		}
		// A stale destination sidecar may link to a directory the source
		// reaches directly. Traversal of its parent requires no metadata.
		src := filepath.Join(guarded, "ordinary", "input")
		dst := filepath.Join(base, "destination")
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: src, DestinationDir: dst, Name: "copy.db"})
		if err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(snap.Path); err != nil || string(body) != "database" {
			t.Fatalf("capture under restricted ancestor: %q, %v", body, err)
		}
		if _, err := os.Lstat(filepath.Join(dst, "copy.db-wal")); !os.IsNotExist(err) {
			t.Fatalf("stale destination sidecar: %v", err)
		}
		// The intermediate link uses the planned output name in a different
		// directory. The absent destination proves it cannot replace the link.
		other := filepath.Join(base, "other")
		dangling := filepath.Join(guarded, "source")
		snap, err = SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: dangling, DestinationDir: other, Name: "copy.db"})
		if err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(snap.Path); err != nil || string(body) != "database" {
			t.Fatalf("independent dangling input: %q, %v", body, err)
		}
		if _, err := os.Stat(dangling + "-wal"); !os.IsNotExist(err) {
			t.Fatalf("independent source WAL became readable: %v", err)
		}
		// Both leaf lookups now see a missing entry; only the destination
		// contains the owned staging directory.
		if _, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: dangling, DestinationDir: other, Name: "missing"}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dangling + "-wal"); !os.IsNotExist(err) {
			t.Fatalf("absent endpoint became readable: %v", err)
		}
		sourceFile := filepath.Join(guarded, "direct")
		before, err := os.Stat(sourceFile)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"direct-wal", "hardlink.db"} {
			snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: sourceFile, DestinationDir: other, Name: name})
			if err != nil {
				t.Errorf("independent entry %q: %v", name, err)
				continue
			}
			if data, err := os.ReadFile(snap.Path); err != nil || string(data) != "independent" {
				t.Fatalf("capture %q: %q, %v", name, data, err)
			}
		}
		if after, err := os.Stat(sourceFile); err != nil || !os.SameFile(before, after) {
			t.Fatalf("replaced independent input: %v", err)
		}
		return
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guarded := filepath.Join(base, "guarded")
	for _, child := range []string{"ordinary", "dest", "physical/inner", "physical/dest"} {
		if err := os.MkdirAll(filepath.Join(guarded, child), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("physical/inner", filepath.Join(guarded, "alias")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "input"), "data")
	writeFile(t, filepath.Join(guarded, "ordinary", "input"), "database")
	dst := filepath.Join(base, "destination")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(guarded, "ordinary"), filepath.Join(dst, "copy.db-wal")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(guarded, "source"), "database")
	if err := os.Symlink("copy.db", filepath.Join(guarded, "source-wal")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(guarded, "copy.db")); err != nil {
		t.Fatal(err)
	}
	direct := filepath.Join(guarded, "direct")
	writeFile(t, direct, "independent")
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(direct, filepath.Join(other, "hardlink.db-wal")); err != nil {
		t.Fatal(err)
	}
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-read-metadata (literal %q))", guarded)
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^TestCaptureThroughMetadataRestrictedAncestor$", "--", "capture-access-child", base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restricted capture: %v\n%s", err, out)
	}
}
