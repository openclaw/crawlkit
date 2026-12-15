//go:build unix

package snapshot

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPublishedPackFilesRetainOwnerAccess(t *testing.T) {
	if os.Args[len(os.Args)-1] != "snapshot-umask-child" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPublishedPackFilesRetainOwnerAccess$", "--", "snapshot-umask-child")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("masked snapshot publication: %v\n%s", err, out)
		}
		return
	}

	root, source := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "media"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "note"), []byte("sidecar"), 0o600); err != nil {
		t.Fatal(err)
	}
	db := exportTestDB(t, "create table items (id integer); insert into items values (1)")
	// Mask only file publication, after Export has created its generation
	// directory. The destination directories stay writable in this fixture.
	previous := unix.Umask(0o077)
	defer unix.Umask(previous)
	manifest, err := Export(t.Context(), ExportOptions{DB: db, RootDir: root, Tables: []string{"items"},
		Filter: func(string, map[string]any) (bool, error) {
			unix.Umask(0o477)
			return true, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = SyncSidecarTree(t.Context(), SidecarTreeOptions{SourceDir: source, RootDir: root, TargetDir: "media"})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Tables) != 1 || len(manifest.Tables[0].Files) != 1 {
		t.Fatal("expected one table shard")
	}
	for _, rel := range []string{ManifestName, manifest.Tables[0].Files[0], "media/note"} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %o, want 600", rel, got)
		}
		if _, err := os.ReadFile(path); err != nil {
			t.Errorf("reopen %s: %v", rel, err)
		}
	}
}
