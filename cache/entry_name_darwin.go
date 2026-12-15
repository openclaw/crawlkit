package cache

import (
	"errors"
	"os"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"golang.org/x/sys/unix"
)

// APFS applies the volume's filename comparison to each sibling stage.
// Ask the filesystem which spelling reaches one private entry.
func stagedSQLiteNameMatch(stage, first, second string) (same, known bool, err error) {
	var fs unix.Statfs_t
	if stage == "" || unix.Statfs(stage, &fs) != nil || unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" {
		return false, false, nil
	}
	// The previous directory is empty until publication starts.
	root, err := os.OpenRoot(pathjoin.Under(stage, "previous"))
	if err != nil {
		return false, false, err
	}
	defer root.Close()
	if err := root.Mkdir(first, 0o700); err != nil {
		return false, false, err
	}
	defer func() { err = errors.Join(err, root.Remove(first)) }()
	_, err = root.Lstat(second)
	if errors.Is(err, os.ErrNotExist) {
		return false, true, nil
	}
	return err == nil, true, err
}
