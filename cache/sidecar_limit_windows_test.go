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
		{strings.Repeat("é", limit-4) + "-wal", windows.ERROR_INVALID_NAME, false},
		{"db-wal", windows.ERROR_INVALID_NAME, false},
		{strings.Repeat("x", limit) + "-wal", os.ErrPermission, false},
	} {
		path := filepath.Join(dir, tc.leaf)
		if got := absentLongSidecar(path, tc.err); got != tc.want {
			t.Errorf("absent sidecar for %q (%v) = %v, want %v", tc.leaf, tc.err, got, tc.want)
		}
	}
}
