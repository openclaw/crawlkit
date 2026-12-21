package cache

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
			checkRestrictedCapture(t, selected, bundle.Path)
			file, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: spelled, Name: component})
			if err != nil {
				t.Fatal(err)
			}
			checkRestrictedCapture(t, selected, file.Path)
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

func checkRestrictedCapture(t *testing.T, selected, path string) {
	t.Helper()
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

func TestSnapshotSQLiteKeepsTraversableLinkWithRestrictedTarget(t *testing.T) {
	const child = "restricted-link-target"
	if len(os.Args) >= 6 && os.Args[len(os.Args)-4] == child {
		args := os.Args[len(os.Args)-3:]
		base, name, mode := args[0], args[1], args[2]
		dir := filepath.Join(base, "out")
		stored := filepath.Join(dir, name)
		if _, err := os.Stat(stored); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("link target metadata must be denied: %v", err)
		}
		source := filepath.Join(base, "source", "input")
		destination := dir
		switch mode {
		case "source":
			source = filepath.Join(stored, "input")
		case "destination":
			destination = stored + "/.."
		}
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: destination, Name: "db"})
		if mode == "unrelated" {
			if err != nil || snap.Path != filepath.Join(dir, "db") {
				t.Fatalf("independent capture: %v, %v", snap, err)
			}
			data, err := os.ReadFile(snap.Path)
			if err != nil || string(data) != "original" {
				t.Fatalf("published main: %q, %v", data, err)
			}
		} else if err == nil || snap.Path != "" || !strings.Contains(err.Error(), "would replace directory link") {
			t.Fatalf("expected refusal before promotion: %v, %v", snap, err)
		}
		data, err := os.ReadFile(source)
		if err != nil || string(data) != "original" {
			t.Fatalf("source after capture: %q, %v", data, err)
		}
		return
	}
	for _, name := range []string{"db", "db-wal", "db-shm"} {
		for _, mode := range []string{"source", "destination", "unrelated"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				base, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				dir, source := filepath.Join(base, "out"), filepath.Join(base, "source")
				for _, path := range []string{dir, source, filepath.Join(dir, "sub")} {
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				writeFile(t, filepath.Join(source, "input"), "original")
				denied := source
				if mode == "destination" {
					denied = filepath.Join(dir, "sub")
				}
				link := filepath.Join(dir, name)
				if err := os.Symlink(denied, link); err != nil {
					t.Fatal(err)
				}
				profile := fmt.Sprintf("(version 1)(allow default)(deny file-read-metadata (literal %q))", denied)
				cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0],
					"-test.run=^TestSnapshotSQLiteKeepsTraversableLinkWithRestrictedTarget$", "--", child, base, name, mode)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("restricted link: %v\n%s", err, out)
				}
				if mode != "unrelated" {
					if got, err := os.Readlink(link); err != nil || got != denied {
						t.Fatalf("original link: %q, %v", got, err)
					}
				}
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
					t.Fatalf("unexpected destination entries: %v, %v", entries, err)
				}
			})
		}
	}
}
