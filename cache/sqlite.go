package cache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// SnapshotSQLite copies a SQLite database and its optional WAL/SHM sidecars.
// SourcePath, DestinationDir and Name retain literal whitespace. Ambiguous trailing
// spaces or dots in Windows path components are rejected.
// The caller owns DestinationDir and decides whether snapshots are temporary
// or retained. The caller must exclude concurrent destination readers/writers
// during replacement; publishing three fixed filenames is not atomic. If prior
// entry spellings cannot be observed, rollback restores the contents using the
// requested names and reports that limitation.
func SnapshotSQLite(opts SQLiteSnapshotOptions) (_ SQLiteSnapshot, err error) {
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
	destination, err = captureDirectory(destination)
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("resolve sqlite snapshot directory: %w", err)
	}
	nameErr := checkSQLiteBundleNames(source, destination, name, "")
	if nameErr != nil && !errors.Is(nameErr, os.ErrPermission) {
		return SQLiteSnapshot{}, nameErr
	}
	stage, err := os.MkdirTemp(destination, ".sqlite-snapshot-")
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("create sqlite snapshot staging dir: %w", err)
	}
	retainStage := false
	defer func() {
		if !retainStage {
			if cleanupErr := removeSQLiteStage(stage); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove sqlite snapshot staging at %s: %w", stage, cleanupErr))
			}
		}
	}()
	// If parent metadata was denied, the newly created stage can now
	// distinguish the two directory entries without listing either parent.
	if nameErr != nil {
		if err := checkSQLiteBundleNames(source, destination, name, stage); err != nil {
			return SQLiteSnapshot{}, err
		}
	}
	for _, dir := range []string{"next", "previous"} {
		if err := os.Mkdir(pathjoin.Under(stage, dir), 0o700); err != nil {
			return SQLiteSnapshot{}, err
		}
	}
	stagedPath := pathjoin.Under(stage, "next", name)

	result := SQLiteSnapshot{SourcePath: source, Path: pathjoin.Under(destination, name)}
	copiedSuffixes := map[string]bool{}
	inputs := map[string]os.FileInfo{}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		size, input, err := copyOptionalFile(source+suffix, stagedPath+suffix, opts.MaxFileBytes)
		if err != nil {
			return SQLiteSnapshot{}, err
		}
		if suffix == "" && input == nil {
			return SQLiteSnapshot{}, errors.New("sqlite source disappeared during capture")
		}
		if input != nil {
			inputs[suffix] = input
			copiedSuffixes[suffix] = true
			result.Files = append(result.Files, result.Path+suffix)
			result.SizeBytes += size
		}
	}
	if err := checkSQLiteAbsentSidecars(source, result.Path, stagedPath, stage, inputs); err != nil {
		return SQLiteSnapshot{}, err
	}
	if err := checkSQLiteSourceEntries(source, opts.DestinationDir, result.Path, stage, inputs); err != nil {
		return SQLiteSnapshot{}, err
	}
	retainStage, err = publishSQLiteBundle(stagedPath, pathjoin.Under(stage, "previous", name), result.Path, copiedSuffixes)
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
	targetDir, _ := filepath.Split(target)
	if targetDir == "" {
		targetDir = "."
	}
	var old, published []string
	for _, suffix := range suffixes {
		info, err := os.Lstat(target + suffix)
		if errors.Is(err, os.ErrNotExist) {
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
		names, err = bundleNames(targetDir)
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
			if stored, ok := storedEntryName(target + suffix); ok {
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
			name, err = removedBundleName(targetDir, names)
			if err != nil {
				_, undoErr := rollback(err)
				return true, fmt.Errorf("%w; prior sqlite file retained at %s", undoErr, previous+suffix)
			}
		}
		delete(names, name)
		moved = append(moved, priorPart{suffix, pathjoin.Under(targetDir, name), knownName})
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

func copyOptionalFile(source, target string, maxBytes int64) (int64, os.FileInfo, error) {
	in, err := os.Open(source) // #nosec G304 -- caller explicitly selects the local SQLite source.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil, nil
		}
		return 0, nil, fmt.Errorf("open sqlite snapshot source: %w", err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return 0, nil, fmt.Errorf("stat sqlite snapshot source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, nil, fmt.Errorf("sqlite snapshot source is not a regular file: %s", source)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return 0, nil, fmt.Errorf("sqlite snapshot file %s is %d bytes, exceeds limit %d", source, info.Size(), maxBytes)
	}
	parent, leaf := filepath.Split(target)
	tmp, err := os.CreateTemp(parent, "."+leaf+".tmp-")
	if err != nil {
		return 0, nil, fmt.Errorf("create sqlite snapshot: %w", err)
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
		return 0, nil, err
	}
	copied, exceeded, err := copyLimited(tmp, in, maxBytes)
	if err == nil && exceeded {
		err = fmt.Errorf("sqlite snapshot file %s exceeds limit %d", source, maxBytes)
	}
	if err != nil {
		_ = tmp.Close()
		return 0, nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, nil, err
	}
	if err := tmp.Close(); err != nil {
		return 0, nil, err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return 0, nil, fmt.Errorf("commit sqlite snapshot: %w", err)
	}
	committed = true
	return copied, info, nil
}
