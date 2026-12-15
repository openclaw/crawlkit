//go:build !darwin

package cache

func storedEntryName(string) (string, bool) { return "", false }
