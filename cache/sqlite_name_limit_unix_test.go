//go:build darwin || linux

package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSnapshotSQLiteMainOnlyWithLongOptionalNames(t *testing.T) {
	inputDir, dest := mainOnlyFixtureDirs(t)
	var source, name string
	for length := 255; length > 0; length-- {
		name = strings.Repeat("x", length)
		source = filepath.Join(inputDir, name)
		err := os.WriteFile(source, []byte("main"), 0o600)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.ENAMETOOLONG) || length == 1 {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{inputDir, dest} {
		t.Cleanup(func() {
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Error(err)
			}
		})
	}
	if err := os.Chmod(inputDir, 0o100); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dest, 0o300); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"first", "second"} {
		writeFile(t, source, data)
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dest})
		target := filepath.Join(dest, name)
		if err != nil || snap.Path != target || len(snap.Files) != 1 || snap.Files[0] != target || snap.SizeBytes != int64(len(data)) {
			t.Fatalf("capture = %+v, %v", snap, err)
		}
		got, err := os.ReadFile(snap.Path)
		if err != nil || string(got) != data {
			t.Fatalf("reopen main file: %q, %v", got, err)
		}
	}
	if err := os.Remove(filepath.Join(dest, name)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	assertEmptyDir(t, dest)
}
