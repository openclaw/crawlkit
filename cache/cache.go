package cache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

type SnapshotOptions struct {
	SourcePath   string
	CacheDir     string
	Name         string
	MaxFileBytes int64
	Now          func() time.Time
}

type Snapshot struct {
	SourcePath string    `json:"source_path"`
	Path       string    `json:"path"`
	SizeBytes  int64     `json:"size_bytes"`
	CreatedAt  time.Time `json:"created_at"`
}

// When a parent denies metadata access, child lookups can still succeed. Keep
// the literal traversal unless the cleaned spelling selects the same directory.
func captureDirectory(dir string) (string, error) {
	resolved, err := pathjoin.ResolveDir(dir)
	if !errors.Is(err, os.ErrPermission) {
		return resolved, err
	}
	literal, statErr := os.Stat(dir)
	if statErr != nil {
		return "", err
	}
	clean := filepath.Clean(dir)
	if info, err := os.Stat(clean); err == nil && os.SameFile(info, literal) {
		return clean, nil
	}
	return dir, nil
}

// SnapshotFile copies a file without replacing an existing capture. The cache
// filesystem must support hard links for atomic publication. A name collision
// returns an error matching os.ErrExist.
func SnapshotFile(opts SnapshotOptions) (Snapshot, error) {
	if opts.SourcePath == "" {
		return Snapshot{}, errors.New("source path is required")
	}
	if opts.CacheDir == "" {
		return Snapshot{}, errors.New("cache dir is required")
	}
	info, err := os.Stat(opts.SourcePath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("stat source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, fmt.Errorf("source is not a regular file: %s", opts.SourcePath)
	}
	if opts.MaxFileBytes > 0 && info.Size() > opts.MaxFileBytes {
		return Snapshot{}, fmt.Errorf("source file is %d bytes, exceeds limit %d", info.Size(), opts.MaxFileBytes)
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
		return Snapshot{}, fmt.Errorf("create cache dir: %w", err)
	}
	createdAt := now().UTC()
	name := opts.Name
	if name == "" {
		name = filepath.Base(opts.SourcePath)
	}
	if filepath.Base(name) != name || name == "." || name == ".." {
		return Snapshot{}, fmt.Errorf("snapshot name must be a file name: %q", name)
	}
	leaf := createdAt.Format("20060102T150405Z") + "-" + name
	target := pathjoin.Under(opts.CacheDir, leaf)
	src, err := os.Open(opts.SourcePath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("open source: %w", err)
	}
	defer src.Close()
	tmp, err := os.CreateTemp(opts.CacheDir, "."+leaf+".tmp-")
	if err != nil {
		return Snapshot{}, fmt.Errorf("create snapshot: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return Snapshot{}, fmt.Errorf("chmod snapshot: %w", err)
	}
	copied, exceeded, err := copyLimited(tmp, src, opts.MaxFileBytes)
	if err == nil && exceeded {
		err = fmt.Errorf("source file exceeds limit %d", opts.MaxFileBytes)
	}
	if err != nil {
		_ = tmp.Close()
		return Snapshot{}, fmt.Errorf("copy snapshot: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Snapshot{}, fmt.Errorf("close snapshot: %w", err)
	}
	// Link publishes the complete file only if this name is still available.
	if err := os.Link(tmpPath, target); err != nil {
		return Snapshot{}, fmt.Errorf("commit snapshot: %w", err)
	}
	// Keep the usual resolved spelling when it can reopen the published file.
	// A short directory alias may be the only usable pathname for a deep file.
	if pathjoin.HasPOSIXParent(opts.CacheDir) {
		if dir, err := captureDirectory(opts.CacheDir); err == nil {
			candidate := pathjoin.Under(dir, leaf)
			original, err := os.Stat(target)
			if alternate, altErr := os.Stat(candidate); err == nil && altErr == nil && os.SameFile(original, alternate) {
				target = candidate
			}
		}
	}
	return Snapshot{SourcePath: opts.SourcePath, Path: target, SizeBytes: copied, CreatedAt: createdAt}, nil
}
