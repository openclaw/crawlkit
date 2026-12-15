package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelativeDatabaseRejectsAmbiguousPhysicalName(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	for i, name := range []string{"actual", "seed"} {
		db, err := Open(t.Context(), Options{Path: filepath.Join(root, name), SchemaVersion: i + 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(root, "actual.")
	if rest, unc := strings.CutPrefix(target, `\\`); unc {
		target = `\\?\UNC\` + rest
	} else {
		target = `\\?\` + target
	}
	if err := os.Rename("seed", target); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	if err := os.Symlink(target, "db"); err != nil {
		t.Fatal(err)
	}
	for _, open := range []func() (*Store, error){
		func() (*Store, error) { return Open(t.Context(), Options{Path: "db"}) },
		func() (*Store, error) { return OpenReadOnly(t.Context(), "db") },
	} {
		db, err := open()
		if db != nil {
			_ = db.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "ambiguous trailing spaces or dots") {
			t.Fatalf("open through ambiguous physical name: %v", err)
		}
	}
	db, err := OpenReadOnly(t.Context(), "actual")
	if err != nil {
		t.Fatal(err)
	}
	if version, err := db.SchemaVersion(t.Context()); err != nil || version != 1 {
		t.Fatalf("neighbor version = %d, %v", version, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{target, "actual"} {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	opened, err := Open(t.Context(), Options{Path: "db"})
	if opened != nil {
		_ = opened.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "ambiguous trailing spaces or dots") {
		t.Fatalf("create through dangling ambiguous name: %v", err)
	}
	for _, name := range []string{target, "actual"} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected entry %q after refused creation: %v", name, err)
		}
	}
}
