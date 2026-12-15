//go:build !darwin

package cache

func storedEntryName(string) (string, bool) { return "", false }

func stagedSQLiteNameMatch(string, string, string) (bool, bool, error) { return false, false, nil }
