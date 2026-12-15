//go:build unix

package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWriteTOMLRejectsFIFO(t *testing.T) {
	for _, name := range []string{"no reader", "waiting reader"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := unix.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
			openReader := func() *os.File {
				t.Helper()
				f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
				if err != nil {
					t.Fatal(err)
				}
				return f
			}
			if name == "waiting reader" {
				reader := openReader()
				defer reader.Close()
			}
			done := make(chan error, 1)
			go func() {
				done <- WriteTOML(path, map[string]bool{"updated": true}, 0o600)
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("accepted a FIFO as a config file")
				}
			case <-time.After(2 * time.Second):
				// Let a regressed writer return before removing its fixture.
				reader := openReader()
				defer reader.Close()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
				}
				t.Fatal("blocked writing config to FIFO")
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o644 {
				t.Fatalf("FIFO permissions changed: %v, %v", info, err)
			}
		})
	}
}
