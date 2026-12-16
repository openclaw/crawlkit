//go:build darwin || linux

package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func pathLimitDBName(dir string) string {
	prefix := dir + "/"
	return prefix + strings.Repeat("./", (unix.PathMax-8-len(prefix))/2) + "d"
}

func TestOpenCreatesDatabaseAtPathLimit(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(original, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target/child", filepath.Join(dir, "long-directory-alias")); err != nil {
		t.Fatal(err)
	}
	// Preserve alias/.. so lexical cleanup would create a different database.
	path := pathLimitDBName(dir + "/long-directory-alias/..")
	st, err := Open(t.Context(), Options{Path: path, SchemaVersion: 7})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenReadOnly(t.Context(), filepath.Join(original, "d"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if version, err := reopened.SchemaVersion(t.Context()); err != nil || version != 7 {
		t.Fatalf("stored version = %d, %v", version, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "d")); !os.IsNotExist(err) {
		t.Fatalf("database in lexical parent: %v", err)
	}
}

func TestLongDatabasePublicationPreservesConcurrentCreator(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	target := filepath.Join(dir, "d")
	err = prepareDBFile(pathLimitDBName(dir), func(fd int, temp, dest string) (bool, error) {
		if fd == dbPathFD || dest != "d" {
			t.Fatalf("expected directory-relative publisher, got %d, %q", fd, dest)
		}
		if err := os.WriteFile(target, []byte("concurrent creator"), 0600); err != nil {
			return false, err
		}
		return publishDBFile(fd, temp, dest)
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish over existing file: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "concurrent creator" {
		t.Fatalf("winning entry = %q, %v", got, err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "d" {
		t.Fatalf("entries after collision = %v, %v", entries, err)
	}
}
