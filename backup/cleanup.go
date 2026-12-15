package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

// A link at data/files can reserve an ancestor of data. In that case the
// walk starts inside the attachment tree and must leave every entry alone.
func directoryHasAncestor(path string, wanted os.FileInfo) (bool, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	dir, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return false, err
	}
	for {
		info, err := os.Stat(dir)
		if err != nil || os.SameFile(wanted, info) {
			return err == nil, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}

type backupEntry struct {
	path string
	info os.FileInfo
}

// Size and modification time only narrow the search. SameFile establishes
// identity, and the stored leaf distinguishes hard links in the same parent.
type entryHint struct {
	size     int64
	modified int64
	kind     os.FileMode
}

func hint(info os.FileInfo) entryHint {
	return entryHint{info.Size(), info.ModTime().UnixNano(), info.Mode().Type()}
}

func storedLeaf(entry backupEntry) (string, error) {
	if name, ok := pathjoin.StoredEntryName(entry.path); ok {
		return name, nil
	}
	dir, leaf := filepath.Split(entry.path)
	names, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, name := range names {
		if name.Name() == leaf {
			return leaf, nil
		}
	}
	// On a folding filesystem an alias need not be present in the listing.
	// Without a native stored name, only a unique inode match resolves it.
	var found string
	for _, name := range names {
		info, err := name.Info()
		if err != nil {
			return "", err
		}
		if os.SameFile(info, entry.info) {
			if found != "" {
				return "", fmt.Errorf("ambiguous backup directory entry: %s", entry.path)
			}
			found = name.Name()
		}
	}
	if found == "" {
		return "", fmt.Errorf("backup directory entry disappeared: %s", entry.path)
	}
	return found, nil
}

func sameBackupEntry(a, b backupEntry) (bool, error) {
	if !os.SameFile(a.info, b.info) {
		return false, nil
	}
	ad, al := filepath.Split(a.path)
	bd, bl := filepath.Split(b.path)
	if ad != bd {
		ai, err := os.Stat(ad)
		if err != nil {
			return false, err
		}
		bi, err := os.Stat(bd)
		if err != nil || !os.SameFile(ai, bi) {
			return false, err
		}
	}
	if al == bl {
		return true, nil
	}
	an, err := storedLeaf(a)
	if err != nil {
		return false, err
	}
	bn, err := storedLeaf(b)
	return an == bn, err
}

// Strip only trailing separators. Cleaning the path could change which
// directory the kernel selects when a symlink precedes a parent component.
func entryPath(path string) string {
	volume := len(filepath.VolumeName(path))
	for len(path) > volume && os.IsPathSeparator(path[len(path)-1]) {
		path = path[:len(path)-1]
	}
	if len(path) == volume {
		return ""
	}
	return path
}

// Include the files and directory links traversed by retained names.
// A stale symlink can then be compared and unlinked without following it.
func retainedObjects(ctx context.Context, keep map[string]bool) (map[entryHint][]backupEntry, error) {
	byFile := make(map[entryHint][]backupEntry)
	seen := make(map[string]bool)
	var pending []string
	for path := range keep {
		pending = append(pending, path)
	}
	for len(pending) != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		last := len(pending) - 1
		path := entryPath(pending[last])
		pending = pending[:last]
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		parent, _ := filepath.Split(path)
		pending = append(pending, parent)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			continue
		}
		key := hint(info)
		byFile[key] = append(byFile[key], backupEntry{path, info})
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		// The native resolver detects cycles, including links containing "..".
		if _, err := os.Stat(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		next, err := os.Readlink(path)
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(next) {
			switch {
			case filepath.VolumeName(next) != "":
				next, err = filepath.Abs(next)
				if err != nil {
					return nil, err
				}
			case len(next) > 0 && os.IsPathSeparator(next[0]):
				next = filepath.VolumeName(path) + next
			default:
				next = parent + next
			}
		}
		pending = append(pending, next)
	}
	return byFile, nil
}

// Names already matched verbatim are excluded by the caller. Resolve the
// remaining entries before unlinking anything in the archive.
func unretainedBackupPaths(ctx context.Context, keep map[string]bool, candidates []string) ([]string, error) {
	if len(candidates) == 0 {
		return candidates, ctx.Err()
	}
	byFile, err := retainedObjects(ctx, keep)
	if err != nil {
		return nil, err
	}
	var stale []string
	for _, path := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// An old object name may now be a directory traversed by unrelated
		// or retained paths. A directory is never a ciphertext to unlink.
		if info.IsDir() {
			continue
		}
		retained := false
		for _, entry := range byFile[hint(info)] {
			same, err := sameBackupEntry(entry, backupEntry{path, info})
			if err != nil {
				return nil, err
			}
			if same {
				retained = true
				break
			}
		}
		if !retained {
			stale = append(stale, path)
		}
	}
	return stale, nil
}
