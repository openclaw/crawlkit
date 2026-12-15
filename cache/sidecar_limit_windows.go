package cache

import (
	"errors"
	"path/filepath"

	"github.com/openclaw/crawlkit/internal/pathjoin"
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
	dir, err := pathjoin.OpenMetadata(filepath.Dir(path), windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(dir)
	var limit uint32
	err = windows.GetVolumeInformationByHandle(dir, nil, 0, nil, &limit, nil, nil, 0)
	return err == nil && limit > 0 && len(name)-1 > int(limit)
}
