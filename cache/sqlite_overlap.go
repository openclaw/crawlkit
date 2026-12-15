package cache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

// A main file must not be installed over (or removed as) a sidecar of
// the other bundle. Reserve even absent input sidecars for their database.
func checkSQLiteBundleNames(source, destination, name, stage string) error {
	parent, leaf := filepath.Split(source)
	if leaf != name+"-wal" && leaf != name+"-shm" && name != leaf+"-wal" && name != leaf+"-shm" {
		return nil
	}
	same, err := sqliteParentContainsStage(parent, destination, stage)
	if err != nil {
		return err
	}
	if same {
		return fmt.Errorf("sqlite snapshot source %q and destination %q have overlapping bundle names", source, pathjoin.Under(destination, name))
	}
	return nil
}

// A missing input sidecar can name a future destination through a dangling
// link. Probe each spelling in the populated staging directory so both
// native filename aliases and optional output sidecars are accounted for.
func checkSQLiteAbsentSidecars(source, target, staged, stage string, inputs map[string]os.FileInfo) error {
	targetDir, _ := filepath.Split(target)
	stageDir, _ := filepath.Split(staged)
	for _, suffix := range []string{"-wal", "-shm"} {
		if inputs[suffix] != nil {
			continue
		}
		if err := checkDanglingSQLiteSidecar(source+suffix, stageDir, targetDir, stage); err != nil {
			return err
		}
	}
	return nil
}

func checkDanglingSQLiteSidecar(sidecar, stageDir, targetDir, stage string) error {
	path := sidecar
	for links := 0; links <= 255; links++ {
		info, err := os.Lstat(path)
		if err != nil && !os.IsNotExist(err) && !absentLongSidecar(path, err, stage) {
			return err
		}
		// Promotion can replace an intermediate dangling symlink itself,
		// even when its final target is outside the destination.
		parent, leaf := filepath.Split(path)
		if candidate, err := os.Lstat(pathjoin.Under(stageDir, leaf)); err == nil && candidate.Mode().IsRegular() {
			candidatePath := pathjoin.Under(targetDir, leaf)
			prior, err := os.Lstat(candidatePath)
			if err != nil && !os.IsNotExist(err) && !absentLongSidecar(candidatePath, err, stage) {
				return err
			}
			if info == nil && prior == nil || info != nil && prior != nil && os.SameFile(info, prior) {
				same, err := sqliteParentContainsStage(parent, targetDir, stage)
				if err != nil {
					return err
				}
				if same {
					return fmt.Errorf("sqlite snapshot destination would create source sidecar %q through %q", sidecar, path)
				}
			}
		}
		if info == nil || info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		path, err = sqliteLinkTarget(path)
		if err != nil {
			return err
		}
	}
	return fmt.Errorf("too many sqlite snapshot source links at %q", path)
}

// A searchable directory may deny metadata on itself. The unique staging
// child still identifies the directory for the duration of this capture.
func sqliteParentContainsStage(parent, destination, stage string) (bool, error) {
	same, err := sameSQLiteDir(parent, destination)
	if os.IsNotExist(err) {
		return false, nil
	}
	if stage == "" || !errors.Is(err, os.ErrPermission) {
		return same, err
	}
	child, err := os.Lstat(pathjoin.Under(parent, filepath.Base(stage)))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	owned, err := os.Lstat(stage)
	return err == nil && os.SameFile(child, owned), err
}

func sqliteLinkTarget(path string) (string, error) {
	next, err := os.Readlink(path)
	if err != nil || filepath.IsAbs(next) {
		return next, err
	}
	if filepath.VolumeName(next) != "" {
		return filepath.Abs(next)
	}
	if len(next) > 0 && os.IsPathSeparator(next[0]) {
		return filepath.VolumeName(path) + next, nil
	}
	parent, _ := filepath.Split(path)
	return parent + next, nil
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

func checkSQLiteSourceEntries(source, destination, target, stage string, inputs map[string]os.FileInfo) error {
	for _, role := range []string{"", "-wal", "-shm"} {
		path := target + role
		entry, err := os.Lstat(path)
		if err != nil {
			continue // Publication checks lookup errors before moving any entry.
		}
		object := entry
		if entry.Mode()&os.ModeSymlink != 0 {
			object, err = os.Stat(path)
			// A directory may allow traversal while denying stat on itself.
			if errors.Is(err, os.ErrPermission) || err == nil && object.IsDir() {
				if err := checkSQLiteDirectoryLink(path, stage, entry, source, source+"-wal", source+"-shm", destination); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				continue // A dangling link cannot select a captured regular file.
			}
		}
		for _, input := range []string{"", "-wal", "-shm"} {
			info := inputs[input]
			if input == role || info == nil || !os.SameFile(info, object) {
				continue
			}
			uses, err := sqliteSourceUsesEntry(source+input, path, stage, entry)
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

// Replacing an old link to a directory must leave the caller's source and
// destination usable. Inspect literal prefixes (including those before "..")
// and the targets of links encountered along each path.
func checkSQLiteDirectoryLink(target, stage string, entry os.FileInfo, paths ...string) error {
	seen := make(map[string]bool)
	for len(paths) > 0 {
		last := len(paths) - 1
		path := paths[last]
		paths = paths[:last]
		volume := len(filepath.VolumeName(path))
		for len(path) > volume && os.IsPathSeparator(path[len(path)-1]) {
			path = path[:len(path)-1]
		}
		if len(path) == volume || seen[path] {
			continue
		}
		seen[path] = true
		parent, _ := filepath.Split(path)
		paths = append(paths, parent)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) || absentLongSidecar(path, err, stage) {
			continue
		}
		if errors.Is(err, os.ErrPermission) {
			// On POSIX an ancestor can deny stat and still reveal that it
			// is not a symlink: readlink returns EINVAL for ordinary entries.
			if _, linkErr := os.Readlink(path); errors.Is(linkErr, syscall.EINVAL) {
				continue
			}
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if os.SameFile(info, entry) {
			same, err := sameSQLiteEntry(path, target, stage)
			if err != nil {
				return err
			}
			if same {
				return fmt.Errorf("sqlite snapshot would replace directory link %q used by the capture", target)
			}
		}
		next, err := sqliteLinkTarget(path)
		if err != nil {
			return err
		}
		paths = append(paths, next)
	}
	return nil
}

// Only inspect the source link chain when the destination already selects
// the captured inode. Distinct hard links may be replaced independently.
func sqliteSourceUsesEntry(source, target, stage string, entry os.FileInfo) (bool, error) {
	for links := 0; links <= 255; links++ {
		info, err := os.Lstat(source)
		if err != nil {
			return false, err
		}
		if os.SameFile(info, entry) {
			same, err := sameSQLiteEntry(source, target, stage)
			if err != nil || same {
				return same, err
			}
			// An independent link can lead to the destination at a later hop.
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return false, nil
		}
		source, err = sqliteLinkTarget(source)
		if err != nil {
			return false, err
		}
	}
	return false, fmt.Errorf("too many sqlite snapshot source links at %q", source)
}

func sameSQLiteEntry(a, b, stage string) (bool, error) {
	ad, an := filepath.Split(a)
	bd, bn := filepath.Split(b)
	same, err := sqliteParentContainsStage(ad, bd, stage)
	if err != nil || !same {
		return false, err
	}
	if an == bn {
		return true, nil
	}
	storedA, knownA := pathjoin.StoredEntryName(a)
	storedB, knownB := pathjoin.StoredEntryName(b)
	if knownA && knownB && storedA != storedB {
		return false, nil
	}
	if ad == "" {
		ad = "."
	}
	names, err := bundleNames(ad)
	// Some volumes return one stored name for two hard links to the
	// same symlink. Separate listed names identify separate entries.
	if err == nil && names[an] && names[bn] {
		return false, nil
	}
	if knownA && knownB {
		return true, nil
	}
	if same, known, probeErr := stagedSQLiteNameMatch(stage, an, bn); known || probeErr != nil {
		return same, probeErr
	}
	if err != nil {
		return false, err
	}
	// An aliased spelling of this inode cannot safely distinguish hard links.
	return false, fmt.Errorf("cannot distinguish sqlite source entry %q from destination %q", a, b)
}
