//go:build darwin || linux

package cache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

func TestOverlongASCIILeafRejectsUnicodeContractions(t *testing.T) {
	fold := cases.Fold()
	for r := rune(utf8.RuneSelf); r <= utf8.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		s := norm.NFD.String(fold.String(norm.NFD.String(string(r))))
		if len(s) > 1 && len(s) == utf8.RuneCountInString(s) && unshortenableASCII(s) {
			t.Fatalf("fold of %U can shorten %q", r, s)
		}
	}
	if !unshortenableASCII(strings.Repeat("x", 255) + "-wal") {
		t.Fatal("an ordinary full-length ASCII entry must remain eligible")
	}
}

func TestSQLiteMainOnlyAtLimitWithInternalSpace(t *testing.T) {
	sourceDir, dest := mainOnlyFixtureDirs(t)
	name := strings.Repeat("x", 127) + " " + strings.Repeat("x", 127)
	source := filepath.Join(sourceDir, name)
	writeFile(t, source, "main")
	snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: dest})
	if err != nil || len(snap.Files) != 1 || snap.SizeBytes != 4 {
		t.Fatalf("capture at component limit = %+v, %v", snap, err)
	}
	got, err := os.ReadFile(filepath.Join(dest, name))
	if err != nil || string(got) != "main" {
		t.Fatalf("reopened main = %q, %v", got, err)
	}
}
