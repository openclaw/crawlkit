package store

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// physicalDBPath follows junctions as well as symlinks. Both the existing
// prefix and the final database are passed as absolute paths.
func physicalDBPath(path string) (string, error) {
	name := path
	if len(name) >= 248 && !strings.HasPrefix(name, `\\?\`) && !strings.HasPrefix(name, `\\.\`) {
		if rest, unc := strings.CutPrefix(name, `\\`); unc {
			name = `\\?\UNC\` + rest
		} else {
			name = `\\?\` + name
		}
	}
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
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
