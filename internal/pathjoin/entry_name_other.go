//go:build !darwin && !windows

package pathjoin

func StoredEntryName(string) (string, bool) { return "", false }
