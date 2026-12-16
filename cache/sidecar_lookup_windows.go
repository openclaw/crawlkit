package cache

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"golang.org/x/sys/windows"
)

// Win32 also reports ERROR_INVALID_NAME for a component longer than the
// volume permits. That error alone can describe unrelated invalid paths.
func absentLongSidecar(path string, lookupErr error, _ string) bool {
	lengthError := errors.Is(lookupErr, windows.ERROR_FILENAME_EXCED_RANGE) || errors.Is(lookupErr, syscall.ENAMETOOLONG)
	if !errors.Is(lookupErr, windows.ERROR_INVALID_NAME) && !lengthError {
		return false
	}
	parent, leaf := filepath.Split(path)
	if parent == "" {
		parent = "."
	}
	if exceedsWindowsComponentLimit(parent, leaf) {
		return true
	}
	if !lengthError {
		return false
	}
	// A long complete pathname can still have a representable leaf.
	root, err := os.OpenRoot(parent)
	if err != nil {
		return false
	}
	defer root.Close()
	_, err = root.Lstat(leaf)
	return errors.Is(err, os.ErrNotExist)
}

func exceedsWindowsComponentLimit(parent, leaf string) bool {
	name, err := windows.UTF16FromString(leaf)
	if err != nil {
		return false
	}
	dir, err := pathjoin.OpenMetadata(parent, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(dir)
	var limit uint32
	err = windows.GetVolumeInformationByHandle(dir, nil, 0, nil, &limit, nil, nil, 0)
	return err == nil && limit > 0 && len(name)-1 > int(limit)
}
