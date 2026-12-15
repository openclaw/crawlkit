package cache

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotSQLiteReportsFailedCaptureCleanup(t *testing.T) {
	if len(os.Args) >= 3 && os.Args[len(os.Args)-2] == "cleanup-error-child" {
		base := os.Args[len(os.Args)-1]
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{
			SourcePath: filepath.Join(base, "source"), DestinationDir: filepath.Join(base, "dest"), MaxFileBytes: 1,
		})
		if snap.Path != "" || err == nil || !strings.Contains(err.Error(), "exceeds limit 1") ||
			!strings.Contains(err.Error(), "remove sqlite snapshot staging") {
			t.Fatalf("capture and cleanup errors: %+v, %v", snap, err)
		}
		entries, listErr := os.ReadDir(filepath.Join(base, "dest"))
		if listErr != nil || len(entries) != 1 ||
			!strings.Contains(err.Error(), filepath.Join(base, "dest", entries[0].Name())) {
			t.Fatalf("unreported remaining stage: %v, %v, %v", entries, listErr, err)
		}
		return
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(base, "dest")
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "source"), "exceeds one byte")
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-write-unlink (subpath %q))", destination)
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^TestSnapshotSQLiteReportsFailedCaptureCleanup$", "--", "cleanup-error-child", base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed cleanup: %v\n%s", err, out)
	}
}
