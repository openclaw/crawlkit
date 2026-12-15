// Package pathjoin derives names within a caller-selected filesystem directory.
package pathjoin

import (
	"path/filepath"
	"strings"
)

// Under joins relative child names. On POSIX, the filesystem must resolve
// symlinks in the directory before traversing any following ".." component.
// Callers validate child names according to their own path policy.
func Under(dir string, children ...string) string {
	if filepath.Separator == '/' && strings.Contains("/"+dir+"/", "/../") {
		return strings.TrimRight(dir, "/") + "/" + filepath.Join(children...)
	}
	return filepath.Join(append([]string{dir}, children...)...)
}
