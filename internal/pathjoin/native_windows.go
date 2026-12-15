package pathjoin

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// WindowsPath prepares an ordinary path for an API that bypasses os's long
// path handling. Extended names must be absolute and use backslashes.
func WindowsPath(path string) (*uint16, error) {
	name, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if len(name) >= 248 && !strings.HasPrefix(name, `\\?\`) && !strings.HasPrefix(name, `\\.\`) {
		if rest, unc := strings.CutPrefix(name, `\\`); unc {
			name = `\\?\UNC\` + rest
		} else {
			name = `\\?\` + name
		}
	}
	return windows.UTF16PtrFromString(name)
}

// OpenMetadata follows reparse points without requesting directory listing
// or file contents, and permits concurrent opens, renames and deletes.
func OpenMetadata(path string) (windows.Handle, error) {
	p, err := WindowsPath(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}
