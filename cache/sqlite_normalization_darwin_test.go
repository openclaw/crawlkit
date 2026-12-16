package cache

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSnapshotSQLitePreservesWALAcrossNormalizedSpellings(t *testing.T) {
	seed := filepath.Join(t.TempDir(), "seed.db")
	db, err := sql.Open("sqlite", seed)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var journal string
	if err := db.QueryRow("pragma journal_mode=wal").Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal mode = %q, %v", journal, err)
	}
	if _, err := db.Exec("pragma wal_autocheckpoint=0; create table items(n integer);"); err != nil {
		t.Fatal(err)
	}
	var busy, total, done int
	if err := db.QueryRow("pragma wal_checkpoint(truncate)").Scan(&busy, &total, &done); err != nil || busy != 0 {
		t.Fatalf("checkpoint busy = %d, %v", busy, err)
	}
	read := func(t *testing.T, path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(t *testing.T, path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	main := read(t, seed)
	if _, err := db.Exec("insert into items values (41)"); err != nil {
		t.Fatal(err)
	}
	wal := read(t, seed+"-wal")
	if len(wal) == 0 || !bytes.Equal(main, read(t, seed)) {
		t.Fatal("fixture requires a committed row present only in the WAL")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkRows := func(t *testing.T, path string, want int) {
		t.Helper()
		short := filepath.Join(t.TempDir(), "read.db")
		write(t, short, read(t, path))
		sidecar, err := os.ReadFile(path + "-wal")
		if err == nil {
			write(t, short+"-wal", sidecar)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", short)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var sum int
		if err := db.QueryRow("select coalesce(sum(n),0) from items").Scan(&sum); err != nil || sum != want {
			t.Fatalf("reopened row sum = %d, want %d: %v", sum, want, err)
		}
	}

	for _, spellings := range []struct {
		label, stored, lookup string
		count                 int
	}{
		{"normalization", "각", "\u1100\u1161\u11a8", 85},
		{"case-fold", "ß", "ss", 126},
		{"ligature", "ﬃ", "ffi", 84},
	} {
		t.Run(spellings.label, func(t *testing.T) {
			count := spellings.count
			probe := filepath.Join(t.TempDir(), strings.Repeat(spellings.stored, count)+"-wal")
			if err := os.WriteFile(probe, nil, 0o600); errors.Is(err, syscall.ENAMETOOLONG) {
				count = 251 / len(spellings.stored)
			} else if err != nil {
				t.Fatal(err)
			}
			stored := strings.Repeat(spellings.stored, count)
			lookup := strings.Repeat(spellings.lookup, count)
			for _, reused := range []bool{false, true} {
				fixture := "source"
				if reused {
					fixture = "destination"
				}
				t.Run(fixture, func(t *testing.T) {
					src, dest := t.TempDir(), t.TempDir()
					source, target := filepath.Join(src, lookup), filepath.Join(dest, "copy.db")
					bundle := filepath.Join(src, stored)
					name := "copy.db"
					if reused {
						source, target = filepath.Join(src, "fresh"), filepath.Join(dest, stored)
						bundle, name = target, lookup
						write(t, source, main)
					}
					write(t, bundle, main)
					write(t, bundle+"-wal", wal)
					checkRows(t, bundle, 41)
					alias := filepath.Join(filepath.Dir(bundle), lookup)
					info, aliasErr := os.Stat(alias)
					if aliasErr == nil {
						stored, err := os.Stat(bundle)
						if err != nil || !os.SameFile(info, stored) {
							t.Fatalf("fixture spellings identify different files: %v", err)
						}
					} else if !errors.Is(aliasErr, os.ErrNotExist) && !errors.Is(aliasErr, syscall.ENAMETOOLONG) {
						t.Fatal(aliasErr)
					}
					snapshot, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dest, Name: name})
					if err != nil {
						if snapshot.Path != "" || (!errors.Is(err, syscall.ENAMETOOLONG) && !(errors.Is(aliasErr, os.ErrNotExist) && errors.Is(err, os.ErrNotExist))) {
							t.Fatalf("unexpected refusal: %+v, %v", snapshot, err)
						}
						checkRows(t, bundle, 41)
						if !reused {
							assertEmptyDir(t, dest)
						} else if !bytes.Equal(read(t, bundle+"-wal"), wal) || !bytes.Equal(read(t, bundle), main) {
							t.Fatal("refusal changed the prior bundle")
						}
						return
					}
					if reused && aliasErr != nil {
						checkRows(t, bundle, 41)
						checkRows(t, snapshot.Path, 0)
						return
					}
					if reused {
						if _, err := os.Lstat(target + "-wal"); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("stale destination WAL after successful capture: %v", err)
						}
						checkRows(t, target, 0)
					} else {
						checkRows(t, target, 41)
					}
				})
			}
		})
	}
}
