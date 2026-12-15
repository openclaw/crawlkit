//go:build unix

package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSnapshotShardReadableUnderRestrictiveUmask(t *testing.T) {
	// The umask belongs to the process. Run the masked write in its own copy.
	if os.Args[len(os.Args)-1] != "backup-umask-child" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSnapshotShardReadableUnderRestrictiveUmask$", "--", "backup-umask-child")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("masked publication: %v\n%s", err, out)
		}
		return
	}
	cfg := publicationConfig(t)
	if err := os.MkdirAll(filepath.Join(cfg.Repo, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := unix.Umask(0o477)
	defer unix.Umask(previous)
	shards := []Shard{{Table: "items", Path: "data/items.age", Rows: []int{1}}}
	m, err := WriteSnapshot(t.Context(), cfg, shards, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Shards) != 1 {
		t.Fatalf("published %d shards, want one", len(m.Shards))
	}
	info, err := os.Stat(filepath.Join(cfg.Repo, filepath.FromSlash(m.Shards[0].Path)))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("ciphertext mode = %o, want 600", got)
	}
	records, err := ReadSnapshot(cfg, m)
	if err != nil || len(records) != 1 || string(records[0].Plaintext) != "1\n" {
		t.Fatalf("reopen = %v, %v", records, err)
	}
}
