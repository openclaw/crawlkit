//go:build !windows

package cache

import "os"

func makeStableDir(parent string) (string, error) {
	// Let MkdirTemp traverse the caller's literal path, including all
	// intermediate directories, before deriving any names for children.
	dir, err := os.MkdirTemp(parent, "crawlkit-stable-")
	if err != nil {
		return "", err
	}
	resolved, err := captureDirectory(dir)
	if err != nil {
		_ = os.Remove(dir)
		return "", err
	}
	return resolved, nil
}
