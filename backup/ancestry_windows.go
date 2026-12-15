package backup

import (
	"os"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"golang.org/x/sys/windows"
)

// Resolve the handle so a directory junction in the repository path is
// traversed before parent names are inspected.
func physicalAncestorPath(path string) (string, error) {
	h, err := pathjoin.OpenMetadata(path, 0)
	if err != nil {
		return "", &os.PathError{Op: "open backup directory", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", &os.PathError{Op: "resolve backup directory", Path: path, Err: err}
		}
		if n < uint32(len(buf)) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n)
	}
}
