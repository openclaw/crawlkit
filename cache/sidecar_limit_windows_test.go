package cache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"github.com/openclaw/crawlkit/internal/testfs"
	"golang.org/x/sys/windows"
)

func TestInvalidWindowsSidecarNameNeedsVolumeEvidence(t *testing.T) {
	dir := t.TempDir()
	testfs.DenyListing(t, dir)
	h, err := pathjoin.OpenMetadata(dir, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var maximum uint32
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, &maximum, nil, nil, 0); err != nil || maximum < 5 {
		t.Fatalf("component limit = %d, %v", maximum, err)
	}
	limit := int(maximum)
	for _, tc := range []struct {
		leaf string
		err  error
		want bool
	}{
		{strings.Repeat("x", limit) + "-wal", windows.ERROR_INVALID_NAME, true},
		{strings.Repeat("📁", (limit-4)/2+1) + "-shm", windows.ERROR_INVALID_NAME, true},
		{strings.Repeat("x", limit) + "-shm", windows.ERROR_FILENAME_EXCED_RANGE, true},
		{"db-shm", windows.ERROR_FILENAME_EXCED_RANGE, false},
		{strings.Repeat("é", limit-4) + "-wal", windows.ERROR_INVALID_NAME, false},
		{"db-wal", windows.ERROR_INVALID_NAME, false},
		{strings.Repeat("x", limit) + "-wal", os.ErrPermission, false},
	} {
		path := filepath.Join(dir, tc.leaf)
		if got := absentLongSidecar(path, tc.err, ""); got != tc.want {
			t.Errorf("absent sidecar for %q (%v) = %v, want %v", tc.leaf, tc.err, got, tc.want)
		}
	}
}

func TestWindowsLengthErrorUsesRelativeLeafLookup(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "db-wal")
	missing := filepath.Join(dir, "db-shm")
	writeFile(t, present, "current")
	if !absentLongSidecar(missing, windows.ERROR_FILENAME_EXCED_RANGE, "") ||
		absentLongSidecar(present, windows.ERROR_FILENAME_EXCED_RANGE, "") ||
		absentLongSidecar(missing, windows.ERROR_INVALID_NAME, "") {
		t.Fatal("only a missing, representable leaf following a length error establishes absence")
	}
}

func TestSQLiteCapturesWindowsMaximumMainName(t *testing.T) {
	dir, target := t.TempDir(), t.TempDir()
	h, err := pathjoin.OpenMetadata(dir, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		t.Fatal(err)
	}
	var maximum uint32
	err = windows.GetVolumeInformationByHandle(h, nil, 0, nil, &maximum, nil, nil, 0)
	windows.CloseHandle(h)
	if err != nil || maximum < 5 {
		t.Fatalf("component limit = %d, %v", maximum, err)
	}
	name := strings.Repeat("x", int(maximum))
	source := filepath.Join(dir, name)
	writeFile(t, source, "data")
	testfs.DenyListing(t, dir)
	targetFile := filepath.Join(target, name)
	checkCapture := func(want string) {
		t.Helper()
		got, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: target})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Files) != 1 || got.Files[0] != targetFile || got.SizeBytes != int64(len(want)) {
			t.Fatalf("capture = %#v, want only %q with %d bytes", got, targetFile, len(want))
		}
		content, err := os.ReadFile(targetFile)
		if err != nil || string(content) != want {
			t.Fatalf("published content = %q, error = %v, want %q", content, err, want)
		}
		entries, err := os.ReadDir(target)
		if err != nil || len(entries) != 1 || entries[0].Name() != name {
			t.Fatalf("destination entries = %v, error = %v", entries, err)
		}
	}
	checkCapture("data")
	writeFile(t, source, "replacement")
	checkCapture("replacement")
}
