// Package sqlident quotes the identifiers supported by crawlkit's SQLite helpers.
package sqlident

import (
	"fmt"
	"strings"
)

func Quote(name string) (string, error) {
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "\"\x00") {
		return "", fmt.Errorf("unsafe sqlite identifier: %q", name)
	}
	return `"` + name + `"`, nil
}

// Key folds ASCII letters as SQLite does when comparing identifiers.
func Key(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] < 'A' || name[i] > 'Z' {
			continue
		}
		folded := []byte(name)
		for j := i; j < len(folded); j++ {
			if folded[j] >= 'A' && folded[j] <= 'Z' {
				folded[j] += 'a' - 'A'
			}
		}
		return string(folded)
	}
	return name
}
