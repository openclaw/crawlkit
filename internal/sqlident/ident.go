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
