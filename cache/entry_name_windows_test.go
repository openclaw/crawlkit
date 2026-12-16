package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"github.com/openclaw/crawlkit/internal/testfs"
)

func TestWindowsSQLiteRollbackUsesAvailableEntrySpelling(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "Archive.DB")
	writeFile(t, original, "previous")
	target := filepath.Join(dir, "archive.db")
	if _, err := os.Stat(target); os.IsNotExist(err) {
		target = original
	} else if err != nil {
		t.Fatal(err)
	}
	staged, previous := filepath.Join(t.TempDir(), "new"), filepath.Join(t.TempDir(), "previous")
	writeFile(t, staged+"-wal", "uncommitted")
	expectedName := filepath.Base(target)
	t.Run("named access", func(t *testing.T) {
		testfs.DenyListing(t, dir)
		actual, known := pathjoin.StoredEntryName(target)
		retained, err := publishSQLiteBundle(staged, previous, target, "", map[string]bool{"": true, "-wal": true})
		if err == nil || retained {
			t.Fatalf("failed main promotion: retained=%v, err=%v", retained, err)
		}
		var rename *os.LinkError
		if !errors.As(err, &rename) || rename.Op != "rename" || rename.Old != staged ||
			rename.New != target || !errors.Is(rename.Err, os.ErrNotExist) {
			t.Fatalf("expected missing staged main at promotion, got %v", err)
		}
		if _, stageErr := os.Lstat(staged + "-wal"); !errors.Is(stageErr, os.ErrNotExist) {
			t.Fatalf("WAL promotion did not occur: %v", stageErr)
		}
		if known {
			expectedName = actual
			if actual != filepath.Base(original) || strings.Contains(err.Error(), "prior spelling unavailable") {
				t.Fatalf("known spelling %q was lost: %v", actual, err)
			}
		} else if !strings.Contains(err.Error(), "prior spelling unavailable") {
			t.Fatalf("rollback did not report the unobservable spelling: %v", err)
		}
	})
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != expectedName {
		t.Fatalf("restored entries=%v err=%v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, expectedName))
	if err != nil || string(data) != "previous" {
		t.Fatalf("restored bytes=%q err=%v", data, err)
	}
}
