//go:build !darwin && !linux && !windows

package backup

import (
	"path/filepath"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

func physicalAncestorPath(path string) (string, error) {
	absolute, err := pathjoin.AbsoluteDir(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}
