package cache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestInvalidWindowsSidecarNameNeedsVolumeEvidence(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		leaf string
		err  error
		want bool
	}{
		{strings.Repeat("x", 255) + "-wal", windows.ERROR_INVALID_NAME, true},
		{strings.Repeat("📁", 126) + "-shm", windows.ERROR_INVALID_NAME, true},
		{strings.Repeat("é", 251) + "-wal", windows.ERROR_INVALID_NAME, false},
		{"db-wal", windows.ERROR_INVALID_NAME, false},
		{strings.Repeat("x", 255) + "-wal", os.ErrPermission, false},
	} {
		path := filepath.Join(dir, tc.leaf)
		if got := absentLongSidecar(path, tc.err); got != tc.want {
			t.Errorf("absent sidecar for %q (%v) = %v, want %v", tc.leaf, tc.err, got, tc.want)
		}
	}
}
