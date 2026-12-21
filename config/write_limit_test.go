//go:build unix

package config

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWriteTOMLPreservesConfigOverFileSizeLimit(t *testing.T) {
	const run = "-test.run=^TestWriteTOMLPreservesConfigOverFileSizeLimit$"
	if len(os.Args) == 5 && os.Args[1] == run && os.Args[2] == "--" {
		var previous unix.Rlimit
		if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &previous); err != nil {
			t.Fatal(err)
		}
		limited := previous
		switch os.Args[4] {
		case "0":
			limited.Cur = 0
		case "8":
			limited.Cur = 8
		default:
			t.Fatalf("unexpected test size %q", os.Args[4])
		}
		signal.Ignore(unix.SIGXFSZ)
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &limited); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &previous); err != nil {
				t.Error(err)
			}
		})
		if err := WriteTOML(os.Args[3], map[string]bool{"enabled": false}, 0o600); !errors.Is(err, unix.EFBIG) {
			t.Fatalf("write error = %v, want EFBIG", err)
		}
		return
	}

	for _, cap := range []string{"0", "8"} {
		t.Run(cap, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.toml")
			const original = "enabled = true\n"
			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o640); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], run, "--", path, cap)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("limited writer: %v\n%s", err, out)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != original {
				t.Fatalf("config after refused write = %q, %v", data, err)
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
				t.Fatalf("config mode after refused write = %v, %v, want 0640", info, err)
			}
		})
	}
}
