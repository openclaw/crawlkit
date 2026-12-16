package cache

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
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

func TestStableCopyReportsDeniedFileModeRepair(t *testing.T) {
	if len(os.Args) > 2 && os.Args[len(os.Args)-2] == "denied-file-mode-child" {
		base := os.Args[len(os.Args)-1]
		prior := unix.Umask(0o200)
		defer unix.Umask(prior)
		result, clean, err := CopyStable(t.Context(), filepath.Join(base, "source"), StableOptions{TempDir: filepath.Join(base, "dest")})
		defer clean()
		var pathErr *os.PathError
		if result != "" || !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) ||
			pathErr.Op != "chmod" || filepath.Base(pathErr.Path) != "source" ||
			filepath.Dir(filepath.Dir(pathErr.Path)) != filepath.Join(base, "dest") {
			t.Fatalf("file mode repair = %q, %v", result, err)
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
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-write-mode (require-all (subpath %q) (vnode-type REGULAR-FILE)))", dest)
	cmd := exec.CommandContext(t.Context(), "/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^TestStableCopyReportsDeniedFileModeRepair$", "--", "denied-file-mode-child", base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("denied file mode repair: %v\n%s", err, out)
	}
	assertEmptyDir(t, dest)
}

func TestStableSetupCleanupCanBeRetried(t *testing.T) {
	if len(os.Args) > 2 && os.Args[len(os.Args)-2] == "stable-cleanup-child" {
		base := os.Args[len(os.Args)-1]
		prior := unix.Umask(0o777)
		defer unix.Umask(prior)
		dir, _, cleanup, err := CopyStableFiles(t.Context(), []string{filepath.Join(base, "input")}, StableOptions{TempDir: filepath.Join(base, "dest")})
		if dir != "" || !errors.Is(err, os.ErrPermission) {
			t.Fatalf("dir setup = %q, %v", dir, err)
		}
		cleanup()
		fmt.Println("cleanup pending")
		var advance [1]byte
		if _, err := io.ReadFull(os.Stdin, advance[:]); err != nil {
			t.Fatal(err)
		}
		cleanup()
		cleanup()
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
	chmod := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("/bin/chmod", args...).CombinedOutput(); err != nil {
			t.Fatalf("chmod: %v\n%s", err, out)
		}
	}
	t.Cleanup(func() {
		chmod("-N", dest)
		stages, err := os.ReadDir(dest)
		if err != nil {
			t.Fatal(err)
		}
		for _, stage := range stages {
			chmod("-N", filepath.Join(dest, stage.Name()))
		}
	})
	chmod("+a", "everyone deny delete_child", dest)
	chmod("+a", "everyone deny delete,directory_inherit,only_inherit", dest)
	writeFile(t, filepath.Join(base, "input"), "data")
	profile := fmt.Sprintf("(version 1)(allow default)(deny file-write-mode (subpath %q))", dest)
	cmd := exec.CommandContext(t.Context(), "/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^TestStableSetupCleanupCanBeRetried$", "--", "stable-cleanup-child", base)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("child failed: %v, %s", err, diagnostic.String())
		}
	}()
	reader := bufio.NewReader(out)
	if line, err := reader.ReadString('\n'); line != "cleanup pending\n" || err != nil {
		t.Fatalf("setup handshake = %q, %v", line, err)
	}
	stages, err := os.ReadDir(dest)
	if err != nil || len(stages) != 1 {
		t.Fatalf("pending stages = %v, %v", stages, err)
	}
	chmod("-N", dest)
	chmod("-N", filepath.Join(dest, stages[0].Name()))
	if _, err := in.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	assertEmptyDir(t, dest)
}
