package store

import (
	"os"
	"strings"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"golang.org/x/sys/windows"
)

// physicalDBPath follows junctions as well as symlinks. Both the existing
// prefix and the final database are passed as absolute paths.
func physicalDBPath(path string) (string, error) {
	h, err := pathjoin.OpenMetadata(path, 0)
	if err != nil {
		return "", &os.PathError{Op: "open sqlite path", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", &os.PathError{Op: "resolve sqlite path", Path: path, Err: err}
		}
		if n < uint32(len(buf)) {
			final := windows.UTF16ToString(buf[:n])
			// Returning an ordinary DOS path re-enables Win32 normalization.
			// Validate the target spelling as well as the caller's spelling.
			if err := validatePath(final); err != nil {
				return "", err
			}
			if share, ok := strings.CutPrefix(final, `\\?\UNC\`); ok {
				return `\\` + share, nil
			}
			if dos, ok := strings.CutPrefix(final, `\\?\`); ok && len(dos) >= 3 && dos[1:3] == `:\` {
				return dos, nil
			}
			return final, nil
		}
		// On insufficient space the result includes the terminating NUL.
		buf = make([]uint16, n)
	}
}
