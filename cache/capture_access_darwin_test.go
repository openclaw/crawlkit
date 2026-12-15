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
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-read-metadata (literal %q))", guarded)
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^TestCaptureThroughMetadataRestrictedAncestor$", "--", "capture-access-child", base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restricted capture: %v\n%s", err, out)
	}
}
