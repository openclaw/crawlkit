//go:build unix

package cache

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStableCopyRetainsOwnerAccess(t *testing.T) {
	if os.Args[len(os.Args)-1] != "stable-mode-child" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStableCopyRetainsOwnerAccess$", "--", "stable-mode-child")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("stable copy under restrictive umask: %v\n%s", err, out)
		}
		return
	}

	parent := t.TempDir()
	src := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(src, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	t.Chdir(base)
	if err := os.Mkdir("copies", 0o700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	previous := unix.Umask(0o777)
	defer unix.Umask(previous)
	dir, paths, cleanup, err := CopyStableFiles(t.Context(), []string{src}, StableOptions{TempDir: parent})
	defer cleanup()
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 {
		t.Fatalf("got %d copies, want one", len(paths))
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, paths[0]: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode %o, want %o for %s", got, want, filepath.Base(path))
		}
	}
	relative, copied, release, err := CopyStableFiles(t.Context(), []string{src}, StableOptions{TempDir: "copies"})
	defer release()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(other)
	if len(copied) != 1 {
		t.Fatalf("got %d relative-parent copies, want one", len(copied))
	}
	if contents, readErr := os.ReadFile(copied[0]); readErr != nil || string(contents) != "fixture" {
		t.Fatalf("read relative-parent copy after chdir: %q, %v", contents, readErr)
	}
	release()
	if _, err := os.Stat(relative); !os.IsNotExist(err) {
		t.Fatalf("released directory still present: %v", err)
	}
	assertEmptyDir(t, filepath.Join(base, "copies"))
	data, err := os.ReadFile(paths[0])
	if err != nil || string(data) != "fixture" {
		t.Fatalf("reopen stable copy: data %q, err %v", data, err)
	}
	cleanup()
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("cleanup left %d entries, err %v", len(entries), err)
	}
}
