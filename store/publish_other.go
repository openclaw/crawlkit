//go:build !darwin && !linux && !windows

package store

import "os"

func publishDBFile(temp, path string) (consumed bool, err error) { return false, os.Link(temp, path) }
