package store

import (
	"database/sql"
	"testing"
)

func TestEscapeLike(t *testing.T) {
	tests := map[string]string{
		"plain":       "plain",
		`100%_ready`:  `100\%\_ready`,
		`path\value%`: `path\\value\%`,
	}
	for input, want := range tests {
		if got := EscapeLike(input); got != want {
			t.Errorf("EscapeLike(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestEscapeLikeMatchesLiteralSQLiteBytes(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	value := "x\x81%_"
	var same, different bool
	err = db.QueryRow(`select ? like ? escape '\', ? like ? escape '\'`, value, EscapeLike(value), "x\x81ZZ", EscapeLike(value)).Scan(&same, &different)
	if err != nil || !same || different {
		t.Fatalf("literal match = %t, other = %t, error = %v", same, different, err)
	}
}

func FuzzEscapeLikeLiteral(f *testing.F) {
	for _, seed := range []string{"", "plain", `a%_\b`, "\x80%\xff", "零\x00"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		escaped := EscapeLike(input)
		at := 0
		for i := range len(input) {
			b := input[i]
			if b == '%' || b == '_' || b == '\\' {
				if at == len(escaped) || escaped[at] != '\\' {
					t.Fatalf("missing escape at byte %d", i)
				}
				at++
			}
			if at == len(escaped) || escaped[at] != b {
				t.Fatalf("literal changed at byte %d", i)
			}
			at++
		}
		if at != len(escaped) {
			t.Fatal("extra bytes after escaped literal")
		}
	})
}
