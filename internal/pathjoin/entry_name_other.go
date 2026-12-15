//go:build !darwin

package pathjoin

func StoredEntryName(string) (string, bool) { return "", false }
