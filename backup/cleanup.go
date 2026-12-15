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
	dir, leaf := filepath.Dir(entry.path), filepath.Base(entry.path)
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
	ad, bd := filepath.Dir(a.path), filepath.Dir(b.path)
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
	if filepath.Base(a.path) == filepath.Base(b.path) {
		return true, nil
	}
	an, err := storedLeaf(a)
	if err != nil {
		return false, err
	}
	bn, err := storedLeaf(b)
	return an == bn, err
}

// Names already matched verbatim are excluded by the caller. Resolve the
// remaining entries before unlinking anything in the locked archive.
func unretainedBackupPaths(ctx context.Context, keep map[string]bool, candidates []string) ([]string, error) {
	if len(candidates) == 0 || len(keep) == 0 {
		return candidates, ctx.Err()
	}
	byFile := make(map[entryHint][]backupEntry)
	for path := range keep {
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
		key := hint(info)
		byFile[key] = append(byFile[key], backupEntry{path, info})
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
