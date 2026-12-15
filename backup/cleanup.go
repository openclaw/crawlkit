package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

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

// Include both the selected entry and each leaf it needs for a later open.
// Keep relative link payloads verbatim so the kernel resolves parent components.
func retainedObjects(ctx context.Context, keep map[string]bool) (map[entryHint][]backupEntry, error) {
	byFile := make(map[entryHint][]backupEntry)
	seen := make(map[string]bool)
	for path := range keep {
		for !seen[path] {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			seen[path] = true
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return nil, err
			}
			key := hint(info)
			byFile[key] = append(byFile[key], backupEntry{path, info})
			if info.Mode()&os.ModeSymlink == 0 {
				break
			}
			// Consult the native resolver for cycles before expanding the link.
			if _, err := os.Stat(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			next, err := os.Readlink(path)
			if err != nil {
				return nil, err
			}
			if !filepath.IsAbs(next) {
				parent, _ := filepath.Split(path)
				next = parent + next
			}
			path = next
		}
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
		if info.IsDir() {
			return nil, fmt.Errorf("expected a backup object, found directory: %s", path)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Stat(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if target != nil && target.IsDir() {
				// Other retained names may traverse this directory link.
				continue
			}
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
