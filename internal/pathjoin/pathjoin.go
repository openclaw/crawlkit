// Package pathjoin derives names within a caller-selected filesystem directory.
package pathjoin

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// HasPOSIXParent reports a parent component that must be resolved by the filesystem.
func HasPOSIXParent(dir string) bool {
	return filepath.Separator == '/' && strings.Contains("/"+dir+"/", "/../")
}

// ResolveDir prepares an existing directory for callers that join or walk
// children lexically. Preserve the spelling of ordinary directories.
func ResolveDir(dir string) (string, error) {
	if HasPOSIXParent(dir) {
		// EvalSymlinks can simplify ".." after inspecting its predecessor.
		// Have the kernel traverse the literal path with the caller's permissions.
		if _, err := os.Stat(dir); err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(dir)
	}
	return dir, nil
}

// PhysicalWorkingDir returns the physical name of the current directory for
// callers that bind relative POSIX paths before opening or creating files.
func PhysicalWorkingDir() (string, error) {
	cwd, err := syscall.Getwd()
	if err != nil {
		return "", err
	}
	// A removed working directory can leave Getwd reporting its former name.
	// Verify that the name still identifies the directory held by the process.
	current, err := os.Stat(".")
	if err != nil {
		return "", err
	}
	named, err := os.Stat(cwd)
	if os.IsNotExist(err) {
		return "", syscall.ENOENT
	}
	if err != nil {
		return "", err
	}
	if !os.SameFile(current, named) {
		return "", syscall.ENOENT
	}
	return cwd, nil
}

// AbsoluteDir keeps an existing directory usable after the caller changes
// working directory. Resolve parent components before Abs cleans the path.
func AbsoluteDir(dir string) (string, error) {
	if filepath.Separator == '/' && !filepath.IsAbs(dir) {
		// Getwd in os can return a logical PWD containing symlinks. Anchor
		// the literal spelling before resolving ".." against the filesystem.
		cwd, err := syscall.Getwd()
		if err != nil {
			return "", err
		}
		dir = strings.TrimSuffix(cwd, "/") + "/" + dir
	}
	resolved, err := ResolveDir(dir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

// Under joins relative child names. On POSIX, the filesystem must resolve
// symlinks in the directory before traversing any following ".." component.
// Callers validate child names according to their own path policy.
func Under(dir string, children ...string) string {
	if HasPOSIXParent(dir) {
		return strings.TrimRight(dir, "/") + "/" + filepath.Join(children...)
	}
	return filepath.Join(append([]string{dir}, children...)...)
}
