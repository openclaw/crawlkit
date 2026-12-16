//go:build !darwin

package cache

func stagedSQLiteNameMatch(string, string, string) (bool, bool, error) { return false, false, nil }
