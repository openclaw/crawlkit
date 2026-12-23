package output

import (
	"encoding/json"
	"testing"
)

func TestEscapeLineAndText(t *testing.T) {
	tests := []struct {
		name, value, line, text string
	}{
		{"plain", "café 👋🏽 שלום e\u0301 \u200d", "café 👋🏽 שלום e\u0301 \u200d", "café 👋🏽 שלום e\u0301 \u200d"},
		{"controls", "a\a\x1b[1mb\x7f\u009b", `a\u0007\u001b[1mb\u007f\u009b`, `a\u0007\u001b[1mb\u007f\u009b`},
		{"layout", "a\tb\nc", `a\u0009b\u000ac`, "a\tb\nc"},
		{"carriage return", "a\r\nb\rc", `a\u000d\u000ab\u000dc`, "a\nb\\u000dc"},
		{"separators", "a\u2028b\u2029c", `a\u2028b\u2029c`, `a\u2028b\u2029c`},
		{"invalid UTF-8", "a\x9bb\ufffd", "a\\x9bb\ufffd", "a\\x9bb\ufffd"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EscapeLine(tc.value); got != tc.line {
				t.Errorf("EscapeLine = %q, want %q", got, tc.line)
			}
			if got := EscapeText(tc.value); got != tc.text {
				t.Errorf("EscapeText = %q, want %q", got, tc.text)
			}
		})
	}
}

func TestEscapeTextKeepsJSONValues(t *testing.T) {
	want := "a\a\x7f\u009b\r\nb"
	data, err := json.MarshalIndent(map[string]string{"text": want}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(EscapeText(string(data))), &got); err != nil {
		t.Fatal(err)
	}
	if got["text"] != want {
		t.Fatalf("text = %q, want %q", got["text"], want)
	}
}
