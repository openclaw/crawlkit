//go:build !darwin && !linux && !windows

package store

import "os"

func publishDBFile(temp, path string) error { return os.Link(temp, path) }
