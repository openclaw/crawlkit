package cache

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Win32 also reports ERROR_INVALID_NAME for a component longer than the
// volume permits. That error alone can describe unrelated invalid paths.
func exceedsSidecarComponentLimit(path string, err error) bool {
	if !errors.Is(err, windows.ERROR_INVALID_NAME) && !errors.Is(err, windows.ERROR_FILENAME_EXCED_RANGE) {
		return false
	}
	name, err := windows.UTF16FromString(filepath.Base(path))
	if err != nil {
		return false
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return false
	}
	defer dir.Close()
	var limit uint32
	err = windows.GetVolumeInformationByHandle(windows.Handle(dir.Fd()), nil, 0, nil, &limit, nil, nil, 0)
	return err == nil && limit > 0 && len(name)-1 > int(limit)
}
