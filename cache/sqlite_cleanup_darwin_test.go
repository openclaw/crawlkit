package cache

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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

func TestSnapshotSQLiteReportsReachableRollbackDirectory(t *testing.T) {
	const child = "rollback-directory-child"
	if len(os.Args) >= 3 && os.Args[len(os.Args)-2] == child {
		base := os.Args[len(os.Args)-1]
		dir := filepath.Join(base, "link") + "/../dest"
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: filepath.Join(base, "source"), DestinationDir: dir, Name: "copy.db"})
		if err == nil || snap.Path != "" {
			t.Fatalf("forced rollback: %+v, %v", snap, err)
		}
		_, tail, ok := strings.Cut(err.Error(), "recovery files retained at ")
		if !ok {
			t.Fatal(err)
		}
		location, _, ok := strings.Cut(tail, ": ")
		if !ok {
			t.Fatal(err)
		}
		recovery, err := os.OpenRoot(location)
		if err != nil {
			t.Fatalf("open reported directory %q: %v", location, err)
		}
		defer recovery.Close()
		data, err := recovery.ReadFile("copy.db")
		if err != nil || string(data) != "previous database" {
			t.Fatalf("original database: %q, %v", data, err)
		}
		assertEmptyDir(t, filepath.Join(base, "dest"))
		return
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"physical/inner", "physical/dest", "dest"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("physical/inner", filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "source"), "new database")
	target := filepath.Join(base, "physical", "dest", "copy.db")
	writeFile(t, target, "previous database")
	// Moving the old database aside is allowed. Both ways back to its
	// fixed destination name (installing and restoring) must fail.
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-write-create (literal %q))", target)
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^TestSnapshotSQLiteReportsReachableRollbackDirectory$", "--", child, base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rollback location: %v\n%s", err, out)
	}
}

func TestSnapshotSQLiteRestoresUnlistedHardLinkedSymlink(t *testing.T) {
	const child = "restore-hard-linked-symlink"
	if len(os.Args) >= 3 && os.Args[len(os.Args)-2] == child {
		base := os.Args[len(os.Args)-1]
		dir := filepath.Join(base, "out")
		if _, err := os.ReadDir(dir); !os.IsPermission(err) {
			t.Fatalf("destination listing should be denied: %v", err)
		}
		snap, err := SnapshotSQLite(SQLiteSnapshotOptions{
			SourcePath: filepath.Join(base, "input"), DestinationDir: dir, Name: "db",
		})
		if err == nil || snap.Path != "" || !strings.Contains(err.Error(), "permission") && !strings.Contains(err.Error(), "not permitted") {
			t.Fatalf("expected final main promotion failure: %v, %v", snap, err)
		}
		return
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "out")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "input"), "new database")
	first, prior := filepath.Join(dir, "access"), filepath.Join(dir, "db-wal")
	if err := os.Symlink(base, first); err != nil {
		t.Fatal(err)
	}
	if err := unix.Linkat(unix.AT_FDCWD, first, unix.AT_FDCWD, prior, 0); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(prior)
	if err != nil {
		t.Fatal(err)
	}
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-read-data (literal %q))(deny file-write-create (literal %q))", dir, filepath.Join(dir, "db"))
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0],
		"-test.run=^TestSnapshotSQLiteRestoresUnlistedHardLinkedSymlink$", "--", child, base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("forced rollback: %v\n%s", err, out)
	}
	for _, path := range []string{first, prior} {
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("rollback lost %q: %v", filepath.Base(path), err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("rollback residue: %v, %v", entries, err)
	}
}
