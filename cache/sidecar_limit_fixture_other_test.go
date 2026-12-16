//go:build !darwin && !linux

package cache

import "testing"

func mainOnlyFixtureDirs(t *testing.T) (string, string) {
	t.Helper()
	return t.TempDir(), t.TempDir()
}
