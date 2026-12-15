package jsontext

import (
	"encoding/json"
	"fmt"
	"testing"
	"unicode/utf16"
)

func TestValidateEscapedCodeUnits(t *testing.T) {
	check := func(wire string, want bool) {
		t.Helper()
		if got := Validate([]byte(wire)) == nil; got != want {
			t.Fatalf("Validate(%s) accepted = %v, want %v", wire, got, want)
		}
	}
	for unit := 0; unit <= 0xffff; unit++ {
		escape := fmt.Sprintf("\\u%04X", unit)
		check("\""+escape+"\"", !utf16.IsSurrogate(rune(unit)))
		if !utf16.IsSurrogate(rune(unit)) {
			continue
		}
		check("\"\\uD800"+escape+"\"", unit >= 0xdc00)
		check("\""+escape+"\\uDFFF\"", unit < 0xdc00)
		// A second backslash makes the apparent Unicode escape literal.
		check("\"\\"+escape+"\"", true)
		check("\""+escape+"\\\\uDC00\"", false)
	}
}

func FuzzValidateJSONStrings(f *testing.F) {
	for _, s := range []string{"", "雪", "🚀", "\uFFFD", "\\ud800", "\x00\n", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		encoded, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate(encoded); err != nil {
			t.Fatalf("rejected a JSON-encoded string: %v", err)
		}
		// encoding/json accepts invalid UTF-8 bytes in strings. Validate
		// must reject the text before a decoder replaces a byte with U+FFFD.
		raw := append([]byte{'"', 0xff}, encoded[1:]...)
		if !json.Valid(raw) {
			t.Fatal("fixture no longer has valid JSON syntax")
		}
		if Validate(raw) == nil {
			t.Fatal("accepted invalid UTF-8 in a JSON string")
		}
	})
}
