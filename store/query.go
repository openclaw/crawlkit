package store

import "strings"

// EscapeLike escapes a literal value for a LIKE expression using backslash as
// the SQL ESCAPE character. Callers must add `ESCAPE '\'` to the expression.
func EscapeLike(value string) string {
	var escaped strings.Builder
	for i := range len(value) {
		b := value[i]
		if b == '\\' || b == '%' || b == '_' {
			escaped.WriteByte('\\')
		}
		escaped.WriteByte(b)
	}
	return escaped.String()
}
