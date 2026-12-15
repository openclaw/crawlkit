//go:build !windows

package cache

func exceedsSidecarComponentLimit(string, error) bool { return false }
