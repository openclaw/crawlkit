//go:build !windows

package cache

import (
	"os"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

func makeStableDir(parent string) (string, error) {
	// Let MkdirTemp traverse the caller's literal path, including all
	// intermediate directories, before deriving any names for children.
	dir, err := os.MkdirTemp(parent, "crawlkit-stable-")
	if err != nil {
		return "", err
	}
	// MkdirTemp applies the process umask, including to the owner bits.
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.Remove(dir)
		return "", err
	}
	resolved, err := pathjoin.AbsoluteDir(dir)
	if err != nil {
		_ = os.Remove(dir)
		return "", err
	}
	return resolved, nil
}
