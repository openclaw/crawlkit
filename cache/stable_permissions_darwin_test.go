package cache

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStableCopyWithPrivateCreationModes(t *testing.T) {
	if len(os.Args) > 2 && os.Args[len(os.Args)-2] == "stable-permissions-child" {
		base := os.Args[len(os.Args)-1]
		parent := filepath.Join(base, "dest")
		prior := unix.Umask(0o077)
		defer unix.Umask(prior)
		if err := os.Chmod(parent, 0o700); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("fixture chmod = %v", err)
		}
		result, clean, err := CopyStable(t.Context(), filepath.Join(base, "source"), StableOptions{TempDir: parent})
		defer clean()
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(result)
		if err != nil || string(b) != "contents" {
			t.Fatalf("read copy = %q, %v", b, err)
		}
		return
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(base, "dest")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "source"), "contents")
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-write-mode (subpath %q))", dest)
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^TestStableCopyWithPrivateCreationModes$", "--", "stable-permissions-child", base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stable copy: %v\n%s", err, out)
	}
	assertEmptyDir(t, dest)
}
