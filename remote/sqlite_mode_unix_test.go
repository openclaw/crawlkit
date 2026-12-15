//go:build unix

package remote

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSQLiteBundleOwnerAccessUnderUmask(t *testing.T) {
	if os.Args[len(os.Args)-1] != "bundle-mode-child" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSQLiteBundleOwnerAccessUnderUmask$", "--", "bundle-mode-child")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bundle under restrictive umask: %v\n%s", err, out)
		}
		return
	}
	parent := t.TempDir()
	path := filepath.Join(t.TempDir(), "archive.db")
	const payload = "archive fixture"
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := unix.Umask(0o777)
	defer unix.Umask(previous)
	for _, tc := range []struct {
		name  string
		build func(context.Context, SQLiteBundleBuildOptions) (SQLiteBundleBuild, error)
	}{
		{"mutable", BuildGzipSQLiteBundle},
		{"snapshot", BuildSnapshotGzipSQLiteBundle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle, err := tc.build(t.Context(), SQLiteBundleBuildOptions{
				App: "example", Archive: "fixture", SourcePath: path, WorkDir: parent, ChunkSize: 8,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer bundle.Cleanup()
			files := map[string]os.FileMode{filepath.Dir(bundle.CompressedPath): 0o700, bundle.CompressedPath: 0o600}
			var joined []byte
			for _, part := range bundle.Parts {
				files[part.Path] = 0o600
				data, err := os.ReadFile(part.Path)
				if err != nil {
					t.Fatal(err)
				}
				joined = append(joined, data...)
			}
			for path, want := range files {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != want {
					t.Errorf("%s mode = %o, want %o", filepath.Base(path), got, want)
				}
			}
			compressed, err := os.ReadFile(bundle.CompressedPath)
			if err != nil || !bytes.Equal(compressed, joined) {
				t.Fatalf("reopen or reconstruct bundle: %v", err)
			}
			assertSQLiteBundlePayload(t, string(joined), payload)
			bundle.Cleanup()
			if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
				t.Errorf("cleanup left %d entries, err %v", len(entries), err)
			}
		})
	}
}
