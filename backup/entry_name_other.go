//go:build !darwin

package backup

func resolveLinkedSpelling(string, string, []string, string) (string, error) {
	return "", nil
}
