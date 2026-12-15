//go:build unix

package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPruneRejectsFIFOManifestBeforeDeleting(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(data, "old.age")
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "manifest.json")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep a writer open without supplying any bytes. A blocking read would
	// wait indefinitely. Closing the fixture releases it even on a regression.
	peer, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- RemoveStaleShards(root, nil) }()
	select {
	case err := <-done:
		_ = peer.Close()
		if err == nil {
			t.Fatal("accepted a FIFO manifest")
		}
	case <-time.After(3 * time.Second):
		_ = peer.Close()
		<-done
		t.Fatal("pruning waited for data from a FIFO manifest")
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("object was removed before checking the manifest: %v", err)
	}
}
