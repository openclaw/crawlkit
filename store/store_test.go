package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func TestOpenReadOnlySeesUncheckpointedCommit(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "archive.db")
	writer, err := Open(ctx, Options{Path: path, Schema: "create table events(value text)"})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	if _, err := writer.DB().ExecContext(ctx, "pragma wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	var busy, frames, copied int
	if err := writer.DB().QueryRowContext(ctx, "pragma wal_checkpoint(truncate)").Scan(&busy, &frames, &copied); err != nil {
		t.Fatal(err)
	}
	if busy != 0 || frames != 0 || copied != 0 {
		t.Fatalf("initial checkpoint returned %d, %d, %d", busy, frames, copied)
	}
	if _, err := writer.DB().ExecContext(ctx, "insert into events values ('committed')"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 {
		t.Fatal("expected the commit in the WAL")
	}

	reader, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var value string
	if err := reader.DB().QueryRowContext(ctx, "select value from events").Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "committed" {
		t.Fatalf("read %q from the active writer's database", value)
	}
}

func TestOpenRejectsNewerVersionBeforeSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "archive.db")
	st, err := Open(ctx, Options{Path: path, SchemaVersion: 9, Schema: `
		create table retained(value text);
		insert into retained values('original');
	`})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	rejected, err := Open(ctx, Options{Path: path, SchemaVersion: 8, Schema: `drop table retained;`})
	if rejected != nil {
		rejected.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "newer than supported") {
		t.Fatalf("Open error = %v", err)
	}
	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var value string
	if err := ro.DB().QueryRowContext(ctx, `select value from retained`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "original" {
		t.Fatalf("retained value = %q", value)
	}
}

func TestOpenSchemaFailureDoesNotAdvanceVersion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "archive.db")
	st, err := Open(ctx, Options{Path: path, SchemaVersion: 2})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, err := Open(ctx, Options{Path: path, SchemaVersion: 3, Schema: `invalid SQL`}); err == nil {
		t.Fatal("expected schema failure")
	}
	st, err = Open(ctx, Options{Path: path, SchemaVersion: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	version, err := st.SchemaVersion(ctx)
	if err != nil || version != 2 {
		t.Fatalf("version = %d, error = %v", version, err)
	}
}

func TestWithTxRollsBackPanicAndReleasesConnection(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "archive.db"), Schema: `create table things(value text)`})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sentinel := errors.New("callback panic")
	func() {
		defer func() {
			if got := recover(); got != sentinel {
				t.Errorf("panic = %v, want original sentinel", got)
			}
		}()
		_ = st.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `insert into things values('uncommitted')`); err != nil {
				t.Fatal(err)
			}
			panic(sentinel)
		})
	}()
	queryCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var count int
	if err := st.DB().QueryRowContext(queryCtx, `select count(*) from things`).Scan(&count); err != nil {
		t.Fatalf("connection not reusable: %v", err)
	}
	if count != 0 {
		t.Fatalf("panic committed %d rows", count)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `insert into things values('error')`); err != nil {
			return err
		}
		return sentinel
	}); err != sentinel {
		t.Fatalf("callback error = %v", err)
	}
	if err := st.DB().QueryRowContext(ctx, `select count(*) from things`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("callback error count = %d, error = %v", count, err)
	}
}

func TestAnonymousMemoryStoresAreIndependent(t *testing.T) {
	ctx := context.Background()
	a, err := Open(ctx, Options{Path: ":memory:", Schema: `create table things(value text); insert into things values('a');`, MaxOpenConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(ctx, Options{Path: ":memory:", Schema: `create table things(value text); insert into things values('b');`})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, tc := range []struct {
		store *Store
		want  string
	}{{a, "a"}, {b, "b"}} {
		if tc.store.Path() != ":memory:" {
			t.Fatalf("Path = %q", tc.store.Path())
		}
		var value string
		if err := tc.store.DB().QueryRowContext(ctx, `select value from things`).Scan(&value); err != nil || value != tc.want {
			t.Fatalf("value = %q, error = %v, want %q", value, err, tc.want)
		}
	}
	held, err := a.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	var value string
	if err := a.DB().QueryRowContext(ctx, `select value from things`).Scan(&value); err != nil || value != "a" {
		t.Fatalf("second pooled connection value = %q, error = %v", value, err)
	}
}

func TestExplicitNamedMemoryStoresRemainShared(t *testing.T) {
	ctx := context.Background()
	path := "file:explicit-store-test?mode=memory&cache=shared"
	a, err := Open(ctx, Options{Path: path, Schema: `create table things(value text); insert into things values('shared');`})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var value string
	if err := b.DB().QueryRowContext(ctx, `select value from things`).Scan(&value); err != nil || value != "shared" {
		t.Fatalf("shared value = %q, error = %v", value, err)
	}
}

func TestOpenAppliesSchemaPragmasAndPermissions(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "archive.db")
	st, err := Open(ctx, Options{
		Path:          path,
		Schema:        `create table things(id text primary key, value text not null);`,
		SchemaVersion: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.Path() != path {
		t.Fatalf("path = %q, want %q", st.Path(), path)
	}

	var journalMode string
	if err := st.DB().QueryRowContext(ctx, `pragma journal_mode`).Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if journalMode != "wal" {
		t.Fatalf("journal mode = %q", journalMode)
	}
	version, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("schema version = %d", version)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		got := info.Mode().Perm()
		t.Fatalf("mode = %o", got)
	}
}

func TestWithTxAndQuery(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{
		Path:   filepath.Join(t.TempDir(), "archive.db"),
		Schema: `create table things(id text primary key, value text not null);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `insert into things(id, value) values('a', 'one')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err := st.Query(ctx, `select id, value from things`)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Values[0]["value"] != "one" {
		t.Fatalf("unexpected query result: %+v", result)
	}
}

func TestReadOnlyRejectsWrites(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "archive.db")
	st, err := Open(ctx, Options{
		Path:   path,
		Schema: `create table things(id text primary key);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.DB().ExecContext(ctx, `insert into things(id) values('x')`); err == nil {
		t.Fatal("expected readonly write to fail")
	}
}

func TestExplicitFileURIRejectsLiteralNULBeforeOpening(t *testing.T) {
	t.Chdir(t.TempDir())
	const uri = "file:prefix\x00ignored?cache=private"
	for _, open := range []func() (*Store, error){
		func() (*Store, error) { return Open(t.Context(), Options{Path: uri}) },
		func() (*Store, error) { return OpenReadOnly(t.Context(), uri) },
	} {
		st, err := open()
		if st != nil {
			st.Close()
		}
		if !errors.Is(err, syscall.EINVAL) {
			t.Errorf("invalid SQLite URI error = %v, want EINVAL", err)
		}
	}
	if _, err := os.Stat("prefix"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected truncated filename: %v", err)
	}
}

func TestOpenEscapesURIReservedPathCharacters(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	name := "archive?tenant=a#frag.db"
	if runtime.GOOS == "windows" {
		name = "archive#frag.db"
	}
	path := filepath.Join(dir, name)
	st, err := Open(ctx, Options{
		Path:   path,
		Schema: `create table things(id text primary key, value text not null);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx, `insert into things(id, value) values('a', 'one')`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("literal database path missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "archive")); !os.IsNotExist(err) {
		t.Fatalf("unexpected truncated database stat err = %v", err)
	}

	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var value string
	if err := ro.DB().QueryRowContext(ctx, `select value from things where id = 'a'`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "one" {
		t.Fatalf("value = %q", value)
	}
}

func TestOpenHonorsCallerSQLiteURIParameters(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "archive.db")
	uri := dsn(path, "_journal_mode=delete")
	st, err := Open(ctx, Options{Path: uri})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var journalMode string
	if err := st.DB().QueryRowContext(ctx, `pragma journal_mode`).Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if journalMode != "delete" {
		t.Fatalf("journal mode = %q, want caller-provided delete mode", journalMode)
	}
}

func TestOpenRejectsInvalidCallerSQLiteURIParameters(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "archive.db")
	uri := dsn(path, "_busy_timeout=5s")
	st, err := Open(ctx, Options{Path: uri})
	if st != nil {
		_ = st.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "_busy_timeout") {
		t.Fatalf("Open error = %v, want invalid _busy_timeout error", err)
	}
}

func TestOpenReadOnlyPreservesModeWithCallerSQLiteURIParameters(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "archive.db")
	st, err := Open(ctx, Options{
		Path:   path,
		Schema: `create table things(id text primary key);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	uri := dsn(path, "_query_only=0")
	ro, err := OpenReadOnly(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	var queryOnly int
	if err := ro.DB().QueryRowContext(ctx, `pragma query_only`).Scan(&queryOnly); err != nil {
		t.Fatal(err)
	}
	if queryOnly != 0 {
		t.Fatalf("query_only = %d, want caller-provided 0", queryOnly)
	}
	if _, err := ro.DB().ExecContext(ctx, `insert into things(id) values('x')`); err == nil {
		t.Fatal("mode=ro must reject writes even when the caller disables query_only")
	}
}

func TestDSNUsesAbsoluteWindowsFileURI(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific file URI")
	}
	got := dsn(`C:\Users\runner\archive.db`, "_pragma=foreign_keys(1)")
	if !strings.HasPrefix(got, "file:///C:/Users/runner/archive.db?") {
		t.Fatalf("dsn = %q", got)
	}
}

func TestFTS5Helpers(t *testing.T) {
	query, err := FTS5Terms(`hello "quoted" world`, "AND")
	if err != nil {
		t.Fatal(err)
	}
	if query != `"hello" AND """quoted""" AND "world"` {
		t.Fatalf("query = %q", query)
	}
	if _, err := FTS5Terms("hello", "NEAR"); err == nil {
		t.Fatal("unsupported operator should fail")
	}
	if query := FTS5TokenQuery(`scope-upgrade OR café_2`); query != `"scope" "upgrade" "OR" "café_2"` {
		t.Fatalf("token query = %q", query)
	}
	if query := FTS5TokenQuery("e\u0301clair"); query != "\"e\u0301clair\"" {
		t.Fatalf("decomposed Unicode token query = %q", query)
	}
	for _, input := range []string{"", `-- ""`, `*:^()`} {
		if query := FTS5TokenQuery(input); query != "" {
			t.Fatalf("empty/punctuation-only token query = %q", query)
		}
	}

	ctx := context.Background()
	st, err := Open(ctx, Options{
		Path:   filepath.Join(t.TempDir(), "fts.db"),
		Schema: `create virtual table docs using fts5(id unindexed, body);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	docs := []struct {
		id   string
		body string
	}{
		{id: "plain", body: "scope upgrade"},
		{id: "spaced", body: "scope filler upgrade"},
		{id: "operator", body: "foo OR bar"},
		{id: "unicode", body: "café_2 東京 мир"},
		{id: "decomposed", body: "e\u0301clair"},
	}
	for _, doc := range docs {
		if _, err := st.DB().ExecContext(ctx, `insert into docs(id, body) values (?, ?)`, doc.id, doc.body); err != nil {
			t.Fatal(err)
		}
	}
	queries := []struct {
		input string
		want  string
	}{
		{input: `scope-upgrade`, want: "plain,spaced"},
		{input: `foo" OR bar*`, want: "operator"},
		{input: `café_2 東京 мир`, want: "unicode"},
		{input: "e\u0301clair", want: "decomposed"},
	}
	for _, tt := range queries {
		var got string
		query := FTS5TokenQuery(tt.input)
		err := st.DB().QueryRowContext(ctx, `
			select coalesce(group_concat(id, ','), '')
			from (select id from docs where docs match ? order by id)
		`, query).Scan(&got)
		if err != nil {
			t.Fatalf("query %q: %v", tt.input, err)
		}
		if got != tt.want {
			t.Fatalf("query %q matches %q, want %q", tt.input, got, tt.want)
		}
	}
	if err := OptimizeFTS5(ctx, st.DB(), "docs"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{`bad"table`, "", " \t\n", "bad\x00table"} {
		if err := OptimizeFTS5(ctx, st.DB(), table); err == nil {
			t.Errorf("unsafe FTS table %q should fail", table)
		}
	}
}

func TestOptimizeFTS5PreservesTableName(t *testing.T) {
	for _, name := range []string{" docs", "docs ", " docs "} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "archive.db")})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if _, err := st.DB().ExecContext(ctx, `create virtual table `+QuoteIdent(name)+` using fts5(body);
				create table docs(docs text);`); err != nil {
				t.Fatal(err)
			}
			if err := OptimizeFTS5(ctx, st.DB(), name); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := st.DB().QueryRowContext(ctx, `select count(*) from docs`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("optimization wrote %d rows to the unrelated docs table", count)
			}
			if _, err := st.DB().ExecContext(ctx, `drop table docs`); err != nil {
				t.Fatal(err)
			}
			if err := OptimizeFTS5(ctx, st.DB(), name); err != nil {
				t.Fatalf("optimize literal FTS table without neighbor: %v", err)
			}
		})
	}
}

func TestStorePreservesLiteralDatabasePaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Win32 aliases trailing spaces; covered by the rejection test")
	}
	for _, method := range []string{"write", "readonly"} {
		for _, form := range []string{"path", "uri"} {
			t.Run(method+"/"+form, func(t *testing.T) {
				ctx := context.Background()
				root := t.TempDir()
				literal := filepath.Join(root, "archive.db ")
				neighbor := filepath.Join(root, "archive.db")
				for path, value := range map[string]string{literal: "literal", neighbor: "neighbor"} {
					uri := (&url.URL{Scheme: "file", Path: path}).String()
					db, err := sql.Open("sqlite", uri)
					if err != nil {
						t.Fatal(err)
					}
					_, writeErr := db.ExecContext(ctx, `create table items(value text); insert into items values(?);`, value)
					closeErr := db.Close()
					if writeErr != nil || closeErr != nil {
						t.Fatalf("fixture: write=%v close=%v", writeErr, closeErr)
					}
				}
				path := literal
				if form == "uri" {
					path = (&url.URL{Scheme: "file", Path: literal}).String()
				}
				var st *Store
				var err error
				want := "literal"
				if method == "readonly" {
					st, err = OpenReadOnly(ctx, path)
				} else {
					want = "updated"
					st, err = Open(ctx, Options{Path: path, Schema: `update items set value='updated'`})
				}
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				if st.Path() != path {
					t.Errorf("Path = %q, want %q", st.Path(), path)
				}
				var value string
				if err := st.DB().QueryRowContext(ctx, `select value from items`).Scan(&value); err != nil || value != want {
					t.Errorf("selected value = %q, %v; want %q", value, err, want)
				}
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
				uri := (&url.URL{Scheme: "file", Path: neighbor, RawQuery: "mode=ro"}).String()
				db, err := sql.Open("sqlite", uri)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if err := db.QueryRowContext(ctx, `select value from items`).Scan(&value); err != nil || value != "neighbor" {
					t.Errorf("neighbor value = %q, %v; want neighbor", value, err)
				}
			})
		}
	}
}

func TestStoreRejectsAmbiguousWindowsFilesystemPaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Win32 path aliases")
	}
	for _, method := range []string{"write", "readonly"} {
		for _, suffix := range []string{" ", "."} {
			t.Run(method+"/"+suffix, func(t *testing.T) {
				ctx := context.Background()
				path := filepath.Join(t.TempDir(), "archive.db")
				fixture, err := Open(ctx, Options{Path: path, Schema: `create table items(value text); insert into items values('retained');`})
				if err != nil {
					t.Fatal(err)
				}
				if err := fixture.Close(); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var st *Store
				if method == "readonly" {
					st, err = OpenReadOnly(ctx, path+suffix)
				} else {
					st, err = Open(ctx, Options{Path: path + suffix, Schema: `update items set value='changed'`})
				}
				if st != nil {
					st.Close()
				}
				if err == nil || !strings.Contains(err.Error(), "ambiguous") {
					t.Errorf("expected ambiguous-path rejection, got %v", err)
				}
				if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
					t.Errorf("neighbor changed: bytes=%d read error=%v", len(after), err)
				}
			})
		}
	}
}

func TestReadOnlyPreservesModeWithURIFragments(t *testing.T) {
	for _, suffix := range []string{"?mode=rw", "?mode=rwc", "?mode=rw#fragment", "?mode=rwc#fragment", "#fragment", "#fragment?ignored", "#"} {
		t.Run(suffix, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "archive.db")
			st, err := Open(ctx, Options{Path: path, Schema: `create table things(value text)`})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			uri := strings.TrimSuffix(dsn(path, ""), "?") + suffix
			ro, err := OpenReadOnly(ctx, uri)
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()
			if _, err := ro.DB().ExecContext(ctx, `pragma query_only=0`); err != nil {
				t.Fatal(err)
			}
			if _, err := ro.DB().ExecContext(ctx, `insert into things values('unexpected write')`); err == nil || !strings.Contains(err.Error(), "readonly") {
				t.Fatalf("write error = %v, want read-only rejection", err)
			}
		})
	}
}

func TestEnsureSchemaVersionDoesNotOverwriteConcurrentUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "schema.db")
	older, err := Open(ctx, Options{Path: path, SchemaVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer older.Close()
	newer, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer newer.Close()
	conn, err := older.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var upgraded bool
	var upgradeErr error
	err = conn.Raw(func(driverConn any) error {
		return driverConn.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, operation, _, _, _ string) sqlite.AuthorizerReturnCode {
			if !upgraded && action == sqlite.AuthTransaction && operation == "BEGIN" {
				upgraded = true
				// Advance the other connection just before the older writer's transaction starts.
				upgradeErr = newer.EnsureSchemaVersion(ctx, 3)
			}
			return sqlite.AuthorizerOK
		})
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	err = older.EnsureSchemaVersion(ctx, 2)
	if !upgraded || upgradeErr != nil {
		t.Fatalf("concurrent upgrade reached=%v, error=%v", upgraded, upgradeErr)
	}
	if err == nil || !strings.Contains(err.Error(), "newer than supported") {
		t.Errorf("older upgrade returned %v", err)
	}
	if got, err := newer.SchemaVersion(ctx); err != nil || got != 3 {
		t.Errorf("schema version = %d, %v; want 3", got, err)
	}
}

func TestSchemaVersionRecognizesSQLiteIdentifierCase(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "version.db")
	st, err := Open(ctx, Options{Path: path, Schema: "create table SCHEMA_MIGRATIONS(version integer); insert into SCHEMA_MIGRATIONS values(9); create table retained(v);"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	version, err := st.SchemaVersion(ctx)
	if err != nil || version != 9 {
		t.Errorf("version = %d, %v; want 9", version, err)
	}
	rejected, err := Open(ctx, Options{Path: path, SchemaVersion: 8, Schema: "insert into retained values(1)"})
	if rejected != nil {
		rejected.Close()
	}
	if err == nil {
		t.Fatal("accepted a newer schema")
	}
	var n int
	if err := st.DB().QueryRowContext(ctx, "select count(*) from retained").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rejected open applied its schema: count = %d, %v", n, err)
	}
}

func TestSchemaVersionUsesMainDatabase(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "main.db"), SchemaVersion: 2, MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB().ExecContext(ctx, "create temp table schema_migrations(version integer); insert into temp.schema_migrations values(1)"); err != nil {
		t.Fatal(err)
	}
	if version, err := st.SchemaVersion(ctx); err != nil || version != 2 {
		t.Errorf("read version %d, %v; want persistent version 2", version, err)
	}
	if err := st.EnsureSchemaVersion(ctx, 3); err != nil {
		t.Fatal(err)
	}
	var persistent, temporary int
	if err := st.DB().QueryRowContext(ctx, "select (select version from main.schema_migrations), (select version from temp.schema_migrations)").Scan(&persistent, &temporary); err != nil || persistent != 3 || temporary != 1 {
		t.Fatalf("upgraded versions = main %d, temp %d, error %v", persistent, temporary, err)
	}
}

func TestRelativePathsSelectOneDatabaseAcrossConnections(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	t.Chdir(root)
	// Characters escaped in a SQLite URI must still name the same leaf on disk.
	name := "archives # percent %"
	path := filepath.Join(name, "store.db")
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: path, MaxOpenConns: 2, Schema: "create table retained(v); insert into retained values(7)"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.Path() != path {
		t.Fatalf("Path = %q, want %q", st.Path(), path)
	}
	pinned, err := st.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	// Force both pools to open a new connection after the working directory changes.
	ro.DB().SetMaxIdleConns(0)
	t.Chdir(other)
	for _, db := range []*sql.DB{st.DB(), ro.DB()} {
		var got int
		if err := db.QueryRowContext(ctx, "select v from retained").Scan(&got); err != nil || got != 7 {
			t.Fatalf("read after changing directory = %d, %v", got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(other, name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected second directory: %v", err)
	}
}

func TestCreateDatabaseBelowSymlinkTraversal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX filesystem traversal")
	}
	root := t.TempDir()
	t.Chdir(root)
	target := filepath.Join(root, "physical", "child")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, "link"); err != nil {
		t.Fatal(err)
	}
	st, err := Open(context.Background(), Options{Path: "link/../new/archive.db", Schema: "create table records(v)"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(context.Background(), "physical/new/archive.db")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Query(context.Background(), "select * from records"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created a directory in the lexical parent: %v", err)
	}
}

func TestSchemaVersionWithApplicationCollation(t *testing.T) {
	// RegisterCollationUtf8 applies to all subsequently opened connections.
	if os.Getenv("CRAWLKIT_STORE_COLLATION_FIXTURE") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSchemaVersionWithApplicationCollation$")
		cmd.Env = append(os.Environ(), "CRAWLKIT_STORE_COLLATION_FIXTURE=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		return
	}
	if err := sqlite.RegisterCollationUtf8("NOCASE", strings.Compare); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mixed.db")
	st, err := Open(ctx, Options{Path: path, Schema: `
		create table SCHEMA_MIGRATIONS(version integer);
		insert into SCHEMA_MIGRATIONS values (7);
		create table events(value);
	`})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if version, err := st.SchemaVersion(ctx); err != nil || version != 7 {
		t.Errorf("version = %d, %v", version, err)
	}
	older, err := Open(ctx, Options{Path: path, SchemaVersion: 6, Schema: "insert into events values('older')"})
	if err == nil {
		older.Close()
		t.Fatal("opened newer database")
	}
	var count int
	if err := st.DB().QueryRowContext(ctx, "select count(*) from events").Scan(&count); err != nil || count != 0 {
		t.Errorf("older schema applied: count=%d, err=%v", count, err)
	}
}

func TestFTS5QuotesNULAsTokenSeparator(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "fts.db"), Schema: "create virtual table docs using fts5(body)"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, text := range []string{"first\x00second", "first gap second", "third"} {
		if _, err := st.DB().ExecContext(ctx, "insert into docs(body) values(?)", text); err != nil {
			t.Fatal(err)
		}
	}
	terms, err := FTS5Terms("first\x00second third", "OR")
	if err != nil {
		t.Fatal(err)
	}
	and, err := FTS5Terms("first \x00 second", "AND")
	if err != nil {
		t.Fatal(err)
	}
	implicit, err := FTS5Terms("first \x00 second", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query, want string
	}{
		{FTS5Phrase("first\x00second"), "1"},
		{FTS5Phrase("\x00first\x00"), "1,2"},
		{FTS5Phrase("\x00"), ""},
		{terms, "1,3"},
		{and, "1,2"},
		{implicit, "1,2"},
	} {
		var ids string
		err := st.DB().QueryRowContext(ctx, "select coalesce(group_concat(rowid), '') from (select rowid from docs where docs match ? order by rowid)", tc.query).Scan(&ids)
		if err != nil || ids != tc.want {
			t.Errorf("MATCH %q: ids = %q, %v; want %q", tc.query, ids, err, tc.want)
		}
	}
}

func TestOpenReadOnlyAnonymousMemory(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := t.Context()
	ro, err := OpenReadOnly(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if ro.Path() != ":memory:" {
		t.Fatalf("Path = %q", ro.Path())
	}
	var file string
	if err := ro.DB().QueryRowContext(ctx, "select file from pragma_database_list where name = 'main'").Scan(&file); err != nil || file != "" {
		t.Fatalf("main database file = %q, %v", file, err)
	}
	if _, err := ro.DB().ExecContext(ctx, "create table example(value text)"); err == nil {
		t.Fatal("read-only memory database accepted a write")
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
		t.Fatalf("working directory entries = %v, %v", files, err)
	}
}

func TestRelativeDatabaseSurvivesWorkingDirectoryAliasChange(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	original, next := filepath.Join(root, "original"), filepath.Join(root, "next")
	for i, dir := range []string{original, next} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		st, err := Open(ctx, Options{Path: filepath.Join(dir, "db"), SchemaVersion: i + 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "current")
	connect := func(target string) {
		t.Helper()
		if runtime.GOOS == "windows" {
			// Use fixed command arguments in the temporary directory.
			cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "current", filepath.Base(target))
			cmd.Dir = root
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("create test junction: %v: %s", err, out)
			}
		} else if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	connect(original)
	t.Chdir(link)
	t.Setenv("PWD", link)
	uncreated, err := resolveDBPath("missing.db")
	if err != nil {
		t.Fatal(err)
	}
	pinnedDir, err := os.Stat(filepath.Dir(uncreated))
	if err != nil {
		t.Fatal(err)
	}
	originalDir, err := os.Stat(original)
	if err != nil || !os.SameFile(originalDir, pinnedDir) {
		t.Fatalf("resolved missing database parent %q does not identify %q: %v", filepath.Dir(uncreated), original, err)
	}
	st, err := Open(ctx, Options{Path: "db"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ro, err := OpenReadOnly(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	t.Chdir(root)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	connect(next)
	if err := ensureDBFile(uncreated); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(original, "missing.db")); err != nil {
		t.Fatalf("creation was redirected after path resolution: %v", err)
	}
	for _, opened := range []*Store{st, ro} {
		opened.DB().SetMaxIdleConns(0)
		got, err := opened.SchemaVersion(ctx)
		if err != nil || got != 1 {
			t.Fatalf("reopened database version = %d, %v; want 1", got, err)
		}
	}
}

func TestDatabasePathRequiresFilename(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, suffix := range []string{"", ".", ".."} {
		path := "new.db" + string(os.PathSeparator) + suffix
		st, err := Open(context.Background(), Options{Path: path})
		if st != nil {
			st.Close()
		}
		if err == nil {
			t.Fatalf("Open accepted a directory path %q", path)
		}
		if _, err := os.Stat("new.db"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Open created an entry for directory path %q: %v", path, err)
		}
	}
}

func TestResolveDriveRelativeDatabasePaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive-relative paths")
	}
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	drive := filepath.VolumeName(nested)
	if len(drive) != 2 || drive[1] != ':' {
		t.Skip("requires a drive-letter temporary directory")
	}
	for _, tc := range []struct{ path, want string }{
		{drive + `.\db`, filepath.Join(nested, "db")},
		{drive + `..\db`, filepath.Join(root, "db")},
	} {
		physical, err := filepath.EvalSymlinks(filepath.Dir(tc.want))
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(physical, "db")
		got, err := resolveDBPath(tc.path)
		if err != nil || got != want {
			t.Fatalf("resolveDBPath(%q) = %q, %v; want %q", tc.path, got, err, want)
		}
	}
}

func TestOpenCreatesRelativeDanglingDatabaseTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink fixture")
	}
	t.Chdir(t.TempDir())
	if err := os.Mkdir("archives", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("archives/new.db", "db"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: "db", SchemaVersion: 7})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(ctx, "archives/new.db")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if got, err := ro.SchemaVersion(ctx); err != nil || got != 7 {
		t.Fatalf("target schema version = %d, %v", got, err)
	}
	if target, err := os.Readlink("db"); err != nil || target != "archives/new.db" {
		t.Fatalf("database link changed: %q, %v", target, err)
	}
}

func TestDBCreationCollisionPreservesTransactionLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-owned POSIX record locks")
	}
	ctx := context.Background()
	if os.Getenv("CRAWLKIT_TEST_SQLITE_LOCK_READER") == "1" {
		db, err := sql.Open("sqlite", "file:locked.db?mode=ro&_pragma=busy_timeout(0)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var n int
		err = db.QueryRowContext(ctx, "select count(*) from retained").Scan(&n)
		var sqliteErr *sqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code() != 5 { // SQLITE_BUSY
			t.Fatalf("reader during exclusive transaction: %v", err)
		}
		return
	}
	for _, creatorWins := range []bool{false, true} {
		t.Run(map[bool]string{false: "existing", true: "new"}[creatorWins], func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "locked.db")
			lock := func() {
				t.Helper()
				db, err := sql.Open("sqlite", dsn(path, "_pragma=journal_mode(DELETE)"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				conn, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				if _, err := conn.ExecContext(ctx, "create table retained(v); begin exclusive"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.ExecContext(ctx, "rollback") })
			}
			err := createDBTarget(path, func(dirFD int, temp, dest string) (bool, error) {
				if !creatorWins {
					lock()
				}
				consumed, err := publishDBFile(dirFD, temp, dest)
				if err == nil {
					lock()
				}
				return consumed, err
			})
			if err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDBCreationCollisionPreservesTransactionLock$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CRAWLKIT_TEST_SQLITE_LOCK_READER=1")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("reader lock check: %v\n%s", err, out)
			}
		})
	}
}

func TestPreparedDatabaseLeavesReusedStagingNameAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	var staging string
	err := prepareDBFile(path, func(_ int, temp, dest string) (bool, error) {
		// Simulate the atomic rename publisher, then reuse its vacated name.
		if err := os.Rename(temp, dest); err != nil {
			return false, err
		}
		staging = temp
		return true, os.WriteFile(temp, []byte("unrelated"), 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(staging); err != nil || string(got) != "unrelated" {
		t.Fatalf("vacated name after cleanup = %q, %v", got, err)
	}
}
