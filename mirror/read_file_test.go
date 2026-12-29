package mirror

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func commitBlob(t testing.TB, data []byte) (Options, string) {
	t.Helper()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.RepoPath, "shard.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(t.Context(), opts, "record shard"); err != nil {
		t.Fatal(err)
	}
	commit, err := ResolveCommit(t.Context(), opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return opts, commit
}

func TestReadFileAtSmallBlobs(t *testing.T) {
	for _, want := range [][]byte{{}, {0xff}} {
		opts, commit := commitBlob(t, want)
		data, got, err := ReadFileAt(t.Context(), opts, "HEAD", "shard.bin")
		if err != nil || got != commit || data == nil || !bytes.Equal(data, want) || cap(data) != len(want) {
			t.Fatalf("read %q with capacity %d at %q, %v", data, cap(data), got, err)
		}
	}
}

func TestReadFileAtPartialOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git wrapper")
	}
	opts, _ := commitBlob(t, []byte("full"))
	opts.Git = filepath.Join(t.TempDir(), "git-wrapper")
	if err := os.WriteFile(opts.Git, []byte(`#!/bin/sh
if [ "$1" = "cat-file" ]; then
	printf partial
	if [ -n "$BLOB_TEST_MARKER" ]; then
		: > "$BLOB_TEST_MARKER"
		exec sleep 30
	fi
	echo 'read failed' >&2
	exit 1
fi
exec git "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BLOB_TEST_MARKER", "")
	got, ref, err := ReadFileAt(t.Context(), opts, "HEAD", "shard.bin")
	if err == nil || !strings.Contains(err.Error(), "read failed") || got != nil || ref != "" {
		t.Fatalf("partial output = %q at %q, %v", got, ref, err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("BLOB_TEST_MARKER", marker)
	checkLookupCancellation(t, marker, func(ctx context.Context) error {
		_, _, err := ReadFileAt(ctx, opts, "HEAD", "shard.bin")
		return err
	})
}

func BenchmarkReadFileAt(b *testing.B) {
	for _, size := range []int{1, 8} {
		b.Run(fmt.Sprintf("%dMiB", size), func(b *testing.B) {
			want := make([]byte, size<<20)
			if _, err := rand.NewChaCha8([32]byte{1}).Read(want); err != nil {
				b.Fatal(err)
			}
			opts, commit := commitBlob(b, want)
			b.SetBytes(int64(len(want)))
			b.ReportAllocs()
			var capacity int
			for b.Loop() {
				got, ref, err := ReadFileAt(b.Context(), opts, "HEAD", "shard.bin")
				if err != nil || ref != commit || !bytes.Equal(got, want) {
					b.Fatalf("read %d bytes at %q, %v", len(got), ref, err)
				}
				capacity = cap(got)
			}
			b.ReportMetric(float64(capacity), "cap-B/op")
		})
	}
}
