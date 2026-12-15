package sqlident

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestQuotedKeyResolvesTheSameSQLiteColumn(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	names := []string{"select", "a b", "tab\tname", "éclair", "İIıi", "ß", "Σ", "A👩‍💻Z"}
	for i := 1; i < 256; i++ {
		if i != '"' {
			names = append(names, "A"+string([]byte{byte(i)})+"Z")
		}
	}
	for _, name := range names {
		original, err := Quote(name)
		if err != nil {
			t.Fatalf("Quote(%q): %v", name, err)
		}
		if original != `"`+name+`"` {
			t.Fatalf("Quote(%q) changed the identifier spelling: %q", name, original)
		}
		key := Key(name)
		var canonical string
		if err := db.QueryRow("SELECT lower(?)", name).Scan(&canonical); err != nil || key != canonical {
			t.Fatalf("Key(%q) = %q, SQLite lower = %q, %v", name, key, canonical, err)
		}
		if Key(key) != key {
			t.Fatalf("Key(%q) is not idempotent", name)
		}
		folded, err := Quote(key)
		if err != nil {
			t.Fatalf("Quote(Key(%q)): %v", name, err)
		}
		var got int
		query := "WITH fixture(" + original + ") AS (VALUES (73)) SELECT " + folded + " FROM fixture"
		if err := db.QueryRow(query).Scan(&got); err != nil || got != 73 {
			t.Fatalf("SQLite lookup %q as %q = %d, %v", name, key, got, err)
		}
	}
}

func TestQuoteRefusesUnsupportedNames(t *testing.T) {
	for _, name := range []string{"", "\t\n", "\u00a0", "a\x00b", "a\"b"} {
		if quoted, err := Quote(name); err == nil || quoted != "" {
			t.Fatalf("Quote(%q) = %q, %v", name, quoted, err)
		}
	}
}
