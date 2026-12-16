//go:build unix

package backup

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// The umask belongs to the process. Run each masked write in its own copy.
func inUmaskChild(t *testing.T) bool {
	t.Helper()
	if os.Args[len(os.Args)-1] == "backup-umask-child" {
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "--", "backup-umask-child")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("masked publication: %v\n%s", err, out)
	}
	return false
}

func TestSnapshotShardReadableUnderRestrictiveUmask(t *testing.T) {
	if !inUmaskChild(t) {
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

func TestPublishedIdentityReadableUnderRestrictiveUmask(t *testing.T) {
	if !inUmaskChild(t) {
		return
	}
	dir := t.TempDir()
	previous := unix.Umask(0o477)
	defer unix.Umask(previous)
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		key := filepath.Join(dir, "identity-"+string(profile))
		want, err := EnsureIdentityProfile(key, profile)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(key)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("profile %q identity mode = %o, want 600", profile, got)
		}
		got, err := RecipientFromIdentityProfile(key, profile)
		if err != nil || got != want {
			t.Errorf("profile %q could not recover its published recipient: %v", profile, err)
		}
	}
}

func TestIdentitySurvivesDirectorySyncOpenFailure(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		dir := t.TempDir()
		parent, err := os.Stat(dir)
		profileOK(t, err)
		profileOK(t, os.Chmod(dir, 0o300))
		t.Cleanup(func() { profileOK(t, os.Chmod(dir, 0o700)) })

		// Privileged callers can open this directory despite its mode.
		probe, openErr := os.Open(dir)
		if openErr == nil {
			profileOK(t, probe.Close())
		} else if !errors.Is(openErr, os.ErrPermission) {
			t.Fatal(openErr)
		}

		path := filepath.Join(dir, "identity.age")
		first, err := EnsureIdentityProfile(path, profile)
		if openErr != nil {
			var pe *os.PathError
			if first != "" || !errors.As(err, &pe) || pe.Op != "open" || !filepath.IsAbs(pe.Path) || !errors.Is(err, os.ErrPermission) {
				t.Fatalf("profile %q directory-sync error = %v", profile, err)
			}
			reported, err := os.Stat(pe.Path)
			profileOK(t, err)
			if !os.SameFile(parent, reported) {
				t.Fatal("sync failure reported a different identity directory")
			}
		} else {
			profileOK(t, err)
		}
		survivor, err := RecipientFromIdentityProfile(path, profile)
		profileOK(t, err)
		before, err := os.Stat(path)
		profileOK(t, err)
		key := profileRead(t, path)
		again, err := EnsureIdentityProfile(path, profile)
		profileOK(t, err)
		after, err := os.Stat(path)
		profileOK(t, err)
		if survivor == "" || again != survivor || (openErr == nil && first != survivor) || !os.SameFile(before, after) ||
			after.Mode().Perm() != 0o600 || !bytes.Equal(key, profileRead(t, path)) {
			t.Fatalf("profile %q retry failed to keep the published identity", profile)
		}
		profileOK(t, os.Chmod(dir, 0o700))
		entries, err := os.ReadDir(dir)
		profileOK(t, err)
		if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
			t.Fatal("unexpected entries after identity publication")
		}
	}
}
