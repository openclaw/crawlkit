//go:build !darwin && !linux && !windows

package cache

// Preserve the original lookup error until the native leaf limit can be confirmed.
func absentLongSidecar(string, error) bool { return false }
