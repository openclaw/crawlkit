package cache

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

// A main file must not be installed over (or removed as) a sidecar of
// the other bundle. Reserve even absent input sidecars for their database.
func checkSQLiteBundleNames(source, destination, name string) error {
	parent, leaf := filepath.Split(source)
	if leaf != name+"-wal" && leaf != name+"-shm" && name != leaf+"-wal" && name != leaf+"-shm" {
		return nil
	}
	same, err := sameSQLiteDir(parent, destination)
	if err != nil {
		return err
	}
	if same {
		return fmt.Errorf("sqlite snapshot source %q and destination %q have overlapping bundle names", source, pathjoin.Under(destination, name))
	}
	return nil
}

// If a previously absent input sidecar would be created, it cannot be
// identified by statting the source. Check its spelling against the staged
// main in a fresh sibling directory on the destination filesystem.
func checkSQLiteAbsentSidecars(source, target, staged string, inputs map[string]os.FileInfo) error {
	sourceDir, leaf := filepath.Split(source)
	targetDir, name := filepath.Split(target)
	if leaf == name {
		return nil
	}
	stageDir, _ := filepath.Split(staged)
	for _, suffix := range []string{"-wal", "-shm"} {
		if inputs[suffix] != nil {
			continue
		}
		candidate, err := os.Lstat(pathjoin.Under(stageDir, leaf+suffix))
		if err != nil {
			continue // No staged entry was observed under this spelling.
		}
		main, err := os.Lstat(staged)
		if err != nil {
			return err
		}
		if !os.SameFile(main, candidate) {
			continue
		}
		same, err := sameSQLiteDir(sourceDir, targetDir)
		if err != nil {
			return err
		}
		if same {
			return fmt.Errorf("sqlite snapshot destination %q would create source sidecar %q", target, source+suffix)
		}
	}
	return nil
}

func sameSQLiteDir(a, b string) (bool, error) {
	if a == "" {
		a = "."
	}
	if b == "" {
		b = "."
	}
	if a == b {
		return true, nil
	}
	left, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	right, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(left, right), nil
}

func checkSQLiteSourceEntries(source, target string, inputs map[string]os.FileInfo) error {
	for _, role := range []string{"", "-wal", "-shm"} {
		path := target + role
		entry, err := os.Lstat(path)
		if err != nil {
			continue // Publication checks lookup errors before moving any entry.
		}
		object := entry
		if entry.Mode()&os.ModeSymlink != 0 {
			object, err = os.Stat(path)
			if err != nil {
				continue // A dangling link cannot select a captured regular file.
			}
		}
		for _, input := range []string{"", "-wal", "-shm"} {
			info := inputs[input]
			if input == role || info == nil || !os.SameFile(info, object) {
				continue
			}
			uses, err := sqliteSourceUsesEntry(source+input, path, entry)
			if err != nil {
				return err
			}
			if uses {
				return fmt.Errorf("sqlite snapshot destination %q would replace source entry %q", path, source+input)
			}
		}
	}
	return nil
}

// Only inspect the source link chain when the destination already selects
// the captured inode. Distinct hard links may be replaced independently.
func sqliteSourceUsesEntry(source, target string, entry os.FileInfo) (bool, error) {
	for links := 0; links <= 255; links++ {
		info, err := os.Lstat(source)
		if err != nil {
			return false, err
		}
		if os.SameFile(info, entry) {
			return sameSQLiteEntry(source, target)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return false, nil
		}
		next, err := os.Readlink(source)
		if err != nil {
			return false, err
		}
		if !filepath.IsAbs(next) {
			parent, _ := filepath.Split(source)
			if filepath.Separator == '/' {
				next = parent + next
			} else if filepath.VolumeName(next) == "" && len(next) > 0 && !os.IsPathSeparator(next[0]) {
				next = filepath.Join(parent, next)
			} else if filepath.VolumeName(next) == "" {
				next = filepath.VolumeName(source) + next
			} else {
				next, err = filepath.Abs(next)
				if err != nil {
					return false, err
				}
			}
		}
		source = next
	}
	return false, fmt.Errorf("too many sqlite snapshot source links at %q", source)
}

func sameSQLiteEntry(a, b string) (bool, error) {
	ad, an := filepath.Split(a)
	bd, bn := filepath.Split(b)
	same, err := sameSQLiteDir(ad, bd)
	if err != nil || !same {
		return false, err
	}
	if an == bn {
		return true, nil
	}
	storedA, knownA := storedEntryName(a)
	storedB, knownB := storedEntryName(b)
	if knownA && knownB {
		return storedA == storedB, nil
	}
	if ad == "" {
		ad = "."
	}
	names, err := bundleNames(ad)
	if err != nil {
		return false, err
	}
	if names[an] && names[bn] {
		return false, nil
	}
	// An aliased spelling of this inode cannot safely distinguish hard links.
	return false, fmt.Errorf("cannot distinguish sqlite source entry %q from destination %q", a, b)
}
