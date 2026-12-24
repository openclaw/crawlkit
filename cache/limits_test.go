package cache

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestSnapshotsPreserveDataAtMaximumLimit(t *testing.T) {
	for _, kind := range []string{"file", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "source.db")
			payload := []byte("synthetic snapshot payload")
			if err := os.WriteFile(source, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			var path string
			var size int64
			if kind == "file" {
				result, err := SnapshotFile(SnapshotOptions{SourcePath: source, CacheDir: t.TempDir(), MaxFileBytes: math.MaxInt64})
				if err != nil {
					t.Fatal(err)
				}
				path, size = result.Path, result.SizeBytes
			} else {
				result, err := SnapshotSQLite(SQLiteSnapshotOptions{SourcePath: source, DestinationDir: t.TempDir(), MaxFileBytes: math.MaxInt64})
				if err != nil {
					t.Fatal(err)
				}
				path, size = result.Path, result.SizeBytes
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != string(payload) || size != int64(len(payload)) {
				t.Fatalf("captured %q (%d bytes), want %q", data, size, payload)
			}
		})
	}
}

func TestCopyLimitedStopsAfterOverflowProbe(t *testing.T) {
	source := strings.NewReader("abcdef")
	var target bytes.Buffer
	copied, exceeded, err := copyLimited(&target, source, 3)
	if err != nil || !exceeded || copied != 3 || target.String() != "abc" || source.Len() != 2 {
		t.Fatalf("copy = %d, %t, %v, %q; unread = %d", copied, exceeded, err, target.String(), source.Len())
	}
}

func TestCopyLimitedReturnsProbeError(t *testing.T) {
	probeErr := errors.New("probe failed")
	source := io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(probeErr))
	var target bytes.Buffer
	copied, exceeded, err := copyLimited(&target, source, 3)
	if !errors.Is(err, probeErr) || exceeded || copied != 3 || target.String() != "abc" {
		t.Fatalf("copy = %d, %t, %v, %q; want 3, false, probe error, and abc", copied, exceeded, err, target.String())
	}
}

func TestStableCopyReadBudget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		approved int64
		want     string
	}{
		{"empty approval", 0, "a"},
		{"one growth byte", 2, "abc"},
		{"exact", 4, "abcd"},
		{"maximum", math.MaxInt64, "abcd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.NewReader("abcd")
			var dst bytes.Buffer
			n, err := copyStableBytes(t.Context(), &dst, src, make([]byte, 2), tc.approved)
			if err != nil || n != int64(len(tc.want)) || dst.String() != tc.want || src.Len() != 4-len(tc.want) {
				t.Fatalf("copied %q (%d bytes), %d unread, error %v; want %q", dst.String(), n, src.Len(), err, tc.want)
			}
		})
	}
}

type sizedInfo struct {
	fs.FileInfo
	size int64
}

func (s sizedInfo) Size() int64 { return s.size }

func TestStableBudgetsAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name      string
		sizes     []int64
		limit     int64
		wantTotal string
	}{
		{"at limit", []int64{math.MaxInt64 - 1, 1}, math.MaxInt64, ""},
		{"past signed limit", []int64{math.MaxInt64, 1}, math.MaxInt64, "9223372036854775808"},
		{"past unsigned limit", []int64{math.MaxInt64, math.MaxInt64, 2}, 1, "18446744073709551616"},
		{"unlimited", []int64{math.MaxInt64, math.MaxInt64, math.MaxInt64}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var files []*stableSource
			for _, size := range tc.sizes {
				files = append(files, &stableSource{before: sizedInfo{size: size}})
			}
			err := checkStableBudgets(files, dir, StableOptions{MaxBytes: tc.limit})
			if tc.wantTotal == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			want := fmt.Sprintf("source files are %s bytes, exceed limit %d", tc.wantTotal, tc.limit)
			if err == nil || err.Error() != want {
				t.Fatalf("got %v, want %q", err, want)
			}
		})
	}
}

func TestStableSpaceIncludesOverflowingHeadroom(t *testing.T) {
	dir := t.TempDir()
	_, measured, err := freeBytes(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := []*stableSource{{before: sizedInfo{size: math.MaxInt64}}, {before: sizedInfo{size: math.MaxInt64}}}
	err = checkStableBudgets(files, dir, StableOptions{CheckFreeSpace: true, FreeSpaceHeadroom: 2})
	if !measured {
		if err != nil {
			t.Fatalf("unmeasured space: %v", err)
		}
		return
	}
	var space *InsufficientSpaceError
	if !errors.As(err, &space) || space.Need != math.MaxUint64 || space.Dir != dir || !strings.Contains(err.Error(), "18446744073709551616") {
		t.Fatalf("unexpected space error: %v", err)
	}
}
