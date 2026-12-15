package pathjoin

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// StoredEntryName looks up the directory entry itself. Opening the file by
// handle can lose which hard link was used to reach it.
func StoredEntryName(path string) (string, bool) {
	_, leaf := filepath.Split(path)
	if leaf == "" || leaf == "." || leaf == ".." || strings.ContainsAny(leaf, "*?:") {
		return "", false
	}
	p, err := windows.UTF16PtrFromString(filepath.FromSlash(path))
	if err != nil {
		return "", false
	}
	var data windows.Win32finddata
	handle, err := windows.FindFirstFile(p, &data)
	if err != nil {
		return "", false
	}
	defer windows.FindClose(handle)
	return windows.UTF16ToString(data.FileName[:]), true
}
