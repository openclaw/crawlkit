package cache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

type SQLiteSnapshotOptions struct {
	SourcePath     string
	DestinationDir string
	Name           string
	MaxFileBytes   int64
}

type SQLiteSnapshot struct {
	SourcePath string   `json:"source_path"`
	Path       string   `json:"path"`
	Files      []string `json:"files"`
	SizeBytes  int64    `json:"size_bytes"`
}

// SnapshotSQLite copies a SQLite database and its optional WAL/SHM sidecars.
// SourcePath, DestinationDir and Name retain literal whitespace. Ambiguous trailing
// spaces or dots in Windows path components are rejected.
// The caller owns DestinationDir and decides whether snapshots are temporary
// or retained. The caller must exclude concurrent destination readers/writers
// during replacement; publishing three fixed filenames is not atomic. If prior
// entry spellings cannot be observed, rollback restores the contents using the
// requested names and reports that limitation.
func SnapshotSQLite(opts SQLiteSnapshotOptions) (SQLiteSnapshot, error) {
	source := opts.SourcePath
	if source == "" {
		return SQLiteSnapshot{}, errors.New("sqlite source path is required")
	}
	destination := opts.DestinationDir
	if destination == "" {
		return SQLiteSnapshot{}, errors.New("sqlite destination dir is required")
	}
	for _, path := range []string{source, destination} {
		if err := validateSQLitePath(path); err != nil {
			return SQLiteSnapshot{}, err
		}
	}
	info, err := os.Stat(source)
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("stat sqlite source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return SQLiteSnapshot{}, fmt.Errorf("sqlite source is not a regular file: %s", source)
	}
	name := opts.Name
	if name == "" {
		name = filepath.Base(source)
	}
	if filepath.Base(name) != name || name == "." || name == ".." {
		return SQLiteSnapshot{}, fmt.Errorf("sqlite snapshot name must be a file name: %q", name)
	}
	if err := validateSQLitePath(filepath.Join(destination, name)); err != nil {
		return SQLiteSnapshot{}, err
	}
	if err := os.MkdirAll(destination, 0o700); err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("create sqlite snapshot dir: %w", err)
	}
	destination, err = pathjoin.ResolveDir(destination)
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("resolve sqlite snapshot directory: %w", err)
	}
	stage, err := os.MkdirTemp(destination, ".sqlite-snapshot-")
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("create sqlite snapshot staging dir: %w", err)
	}
	retainStage := false
	defer func() {
		if !retainStage {
			_ = removeSQLiteStage(stage)
		}
	}()
	for _, dir := range []string{"next", "previous"} {
		if err := os.Mkdir(filepath.Join(stage, dir), 0o700); err != nil {
			return SQLiteSnapshot{}, err
		}
	}
	stagedPath := filepath.Join(stage, "next", name)

	result := SQLiteSnapshot{SourcePath: source, Path: filepath.Join(destination, name)}
	copiedSuffixes := map[string]bool{}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		size, copied, err := copyOptionalFile(source+suffix, stagedPath+suffix, opts.MaxFileBytes, suffix != "")
		if err != nil {
			return SQLiteSnapshot{}, err
		}
		if suffix == "" && !copied {
			return SQLiteSnapshot{}, errors.New("sqlite source disappeared during capture")
		}
		if copied {
			copiedSuffixes[suffix] = true
			result.Files = append(result.Files, result.Path+suffix)
			result.SizeBytes += size
		}
	}
	retainStage, err = publishSQLiteBundle(stagedPath, filepath.Join(stage, "previous", name), result.Path, copiedSuffixes)
	if err != nil {
		return SQLiteSnapshot{}, err
	}
	retainStage = true // The committed result owns the outcome of the final cleanup.
	if err := removeSQLiteStage(stage); err != nil {
		return result, fmt.Errorf("sqlite snapshot committed; staging cleanup failed: %w", err)
	}
	return result, nil
}

// Remove the two owned staging subdirectories from inside the stage. Opening
// the destination for a directory listing would require additional permissions.
func removeSQLiteStage(stage string) error {
	// A restrictive umask can prevent creation of even the first child.
	if err := os.Remove(stage); err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	err = errors.Join(root.RemoveAll("next"), root.RemoveAll("previous"), root.Close())
	if err != nil {
		return err
	}
	return os.Remove(stage)
}

func publishSQLiteBundle(staged, previous, target string, copied map[string]bool) (bool, error) {
	suffixes := []string{"", "-wal", "-shm"}
	var old, published []string
	for _, suffix := range suffixes {
		info, err := os.Lstat(target + suffix)
		if errors.Is(err, os.ErrNotExist) || (suffix != "" && absentLongSidecar(target+suffix, err)) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return false, fmt.Errorf("sqlite snapshot destination is not a file: %s", target+suffix)
		}
		old = append(old, suffix)
	}
	var names map[string]bool
	if len(old) > 0 {
		var err error
		names, err = bundleNames(filepath.Dir(target))
		if err != nil && !errors.Is(err, os.ErrPermission) {
			return false, fmt.Errorf("list existing sqlite snapshot names: %w", err)
		}
	}
	type priorPart struct {
		suffix, path string
		knownName    bool
	}
	var moved []priorPart
	rollback := func(cause error) (bool, error) {
		var restoreErr error
		for _, suffix := range published {
			if err := os.Remove(target + suffix); err != nil {
				restoreErr = errors.Join(restoreErr, err)
			}
		}
		for _, part := range moved {
			if err := os.Rename(previous+part.suffix, part.path); err != nil {
				restoreErr = errors.Join(restoreErr, err)
			} else if !part.knownName {
				cause = errors.Join(cause, fmt.Errorf("restored %s under its requested spelling; prior spelling unavailable", part.path))
			}
		}
		if restoreErr != nil {
			return true, errors.Join(cause, fmt.Errorf("restore previous sqlite snapshot; recovery files retained at %s: %w", filepath.Dir(previous), restoreErr))
		}
		return false, cause
	}
	for _, suffix := range old {
		name := filepath.Base(target + suffix)
		knownName := names != nil
		if names == nil {
			if stored, ok := pathjoin.StoredEntryName(target + suffix); ok {
				name, knownName = stored, true
			}
		}
		if err := os.Rename(target+suffix, previous+suffix); err != nil {
			return rollback(err)
		}
		if names != nil && !names[name] {
			// An aliased lookup can match on case or Unicode normalization.
			// Identify the directory entry removed by this rename. Inode
			// comparisons alone cannot distinguish two existing hard links.
			var err error
			name, err = removedBundleName(filepath.Dir(target), names)
			if err != nil {
				_, undoErr := rollback(err)
				return true, fmt.Errorf("%w; prior sqlite file retained at %s", undoErr, previous+suffix)
			}
		}
		delete(names, name)
		moved = append(moved, priorPart{suffix, filepath.Join(filepath.Dir(target), name), knownName})
	}
	// Install the new sidecars before making their corresponding main visible.
	for _, suffix := range []string{"-wal", "-shm", ""} {
		if !copied[suffix] {
			continue
		}
		if err := os.Rename(staged+suffix, target+suffix); err != nil {
			return rollback(err)
		}
		published = append(published, suffix)
	}
	return false, nil
}

func bundleNames(dir string) (map[string]bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		names[entry.Name()] = true
	}
	return names, nil
}

func removedBundleName(dir string, before map[string]bool) (string, error) {
	after, err := bundleNames(dir)
	if err != nil {
		return "", err
	}
	var removed string
	for name := range before {
		if !after[name] {
			if removed != "" {
				return "", errors.New("sqlite snapshot destination changed during replacement")
			}
			removed = name
		}
	}
	if removed == "" {
		return "", errors.New("prior sqlite snapshot entry could not be identified")
	}
	return removed, nil
}

// SQLiteModifiedAfter reports whether path or either WAL/SHM sidecar is strictly
// newer than cutoff. It preserves literal paths and returns false for empty paths,
// zero cutoffs, or ambiguous trailing spaces or dots in Windows path components.
func SQLiteModifiedAfter(path string, cutoff time.Time) bool {
	if path == "" || cutoff.IsZero() || validateSQLitePath(path) != nil {
		return false
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if info, err := os.Stat(path + suffix); err == nil && info.ModTime().After(cutoff) {
			return true
		}
	}
	return false
}

func validateSQLitePath(path string) error {
	if filepath.Separator == '\\' {
		for _, component := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
			if component != "." && component != ".." && strings.TrimRight(component, " .") != component {
				return fmt.Errorf("sqlite snapshot path has ambiguous trailing spaces or dots on Windows: %q", component)
			}
		}
	}
	return nil
}

// Confirm a failed optional lookup relative to its directory. A long full
// pathname alone does not establish that a WAL or SHM entry is absent.
func absentLongSidecar(path string, lookupErr error) bool {
	if exceedsSidecarComponentLimit(path, lookupErr) {
		return true
	}
	tooLong := func(err error) bool {
		// Win32 reports ERROR_FILENAME_EXCED_RANGE for this lookup.
		return errors.Is(err, syscall.ENAMETOOLONG) || (runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(206)))
	}
	if !tooLong(lookupErr) {
		return false
	}
	dir, leaf := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	lookedUp, err := inspectSidecarEntry(dir, leaf)
	return lookedUp && (errors.Is(err, os.ErrNotExist) || tooLong(err))
}

func copyOptionalFile(source, target string, maxBytes int64, sidecar bool) (int64, bool, error) {
	in, err := os.Open(source) // #nosec G304 -- caller explicitly selects the local SQLite source.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || (sidecar && absentLongSidecar(source, err)) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("open sqlite snapshot source: %w", err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return 0, false, fmt.Errorf("stat sqlite snapshot source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, false, fmt.Errorf("sqlite snapshot source is not a regular file: %s", source)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return 0, false, fmt.Errorf("sqlite snapshot file %s is %d bytes, exceeds limit %d", source, info.Size(), maxBytes)
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".part-")
	if err != nil {
		return 0, false, fmt.Errorf("create sqlite snapshot: %w", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return 0, false, err
	}
	copied, exceeded, err := copyLimited(tmp, in, maxBytes)
	if err == nil && exceeded {
		err = fmt.Errorf("sqlite snapshot file %s exceeds limit %d", source, maxBytes)
	}
	if err != nil {
		_ = tmp.Close()
		return 0, false, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, false, err
	}
	if err := tmp.Close(); err != nil {
		return 0, false, err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return 0, false, fmt.Errorf("commit sqlite snapshot: %w", err)
	}
	committed = true
	return copied, true, nil
}
