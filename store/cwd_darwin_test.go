package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRelativeDatabaseAfterWorkingDirectoryRemoval(t *testing.T) {
	for _, history := range []string{"removed", "replaced"} {
		for _, access := range []string{"read", "write"} {
			t.Run(history+"/"+access, func(t *testing.T) {
				base, err := filepath.Abs(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				cwd := filepath.Join(base, "working")
				if err := os.Mkdir(cwd, 0o700); err != nil {
					t.Fatal(err)
				}
				t.Chdir(cwd)
				if err := os.Remove(cwd); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(cwd, "data.db")
				if history == "replaced" {
					neighbor, err := Open(t.Context(), Options{Path: target, SchemaVersion: 1})
					if err != nil {
						t.Fatal(err)
					}
					if err := neighbor.Close(); err != nil {
						t.Fatal(err)
					}
				}

				var db *Store
				if access == "read" {
					db, err = OpenReadOnly(t.Context(), "data.db")
				} else {
					db, err = Open(t.Context(), Options{Path: "data.db", SchemaVersion: 2})
				}
				if db != nil {
					if closeErr := db.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
				}
				if db != nil || !errors.Is(err, os.ErrNotExist) {
					t.Errorf("relative %s open returned a store %t, error %v", access, db != nil, err)
				}

				if history == "removed" {
					if _, err := os.Stat(cwd); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("working directory recreated: %v", err)
					}
					return
				}
				survivor, err := OpenReadOnly(t.Context(), target)
				if err != nil {
					t.Fatal(err)
				}
				defer survivor.Close()
				version, err := survivor.SchemaVersion(t.Context())
				if err != nil || version != 1 {
					t.Fatalf("replacement schema version = %d, %v", version, err)
				}
			})
		}
	}
}
