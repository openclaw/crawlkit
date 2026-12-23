package output

import (
	"fmt"
	"strings"
	"unicode"
)

// EscapeLine returns value as one line of plain text. Control characters,
// including tabs and line breaks, become codes such as \u001b. Use it for names,
// titles, and other labels.
func EscapeLine(value string) string {
	return escapeControls(value, false)
}

// EscapeText returns value as plain text that keeps tabs and line breaks. Other
// control characters become codes such as \u001b. Use it for message bodies and
// formatted JSON.
func EscapeText(value string) string {
	return escapeControls(strings.ReplaceAll(value, "\r\n", "\n"), true)
}

func escapeControls(value string, multiline bool) string {
	var out strings.Builder
	out.Grow(len(value))
	for _, r := range value {
		layout := multiline && (r == '\n' || r == '\t')
		if !layout && (unicode.IsControl(r) || r == '\u2028' || r == '\u2029') {
			fmt.Fprintf(&out, `\u%04x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}
