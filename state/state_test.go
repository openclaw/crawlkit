package state

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func stateTestURI(path string) string {
	name := filepath.ToSlash(path)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	return (&url.URL{Scheme: "file", Path: name}).String()
}

func TestSetPreservesStateWhenUTCYearIsOutOfRange(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", stateTestURI(filepath.Join(t.TempDir(), "state.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, Schema+ScopedSchema+CursorSchema); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	clock := func() time.Time { return now }
	composite := NewWithClock(db, clock)
	scoped := NewScopedWithClock(db, clock)
	cursor := NewCursorWithClock(db, clock)
	for _, tc := range []struct {
		name  string
		set   func(string) error
		query string
	}{
		{"composite", func(v string) error { return composite.Set(ctx, "s", "e", "i", v) }, "select value, updated_at from sync_state"},
		{"scoped", func(v string) error { return scoped.Set(ctx, "s", v) }, "select cursor, updated_at from sync_scoped_state"},
		{"cursor", func(v string) error { return cursor.Set(ctx, "s", "e", "i", v) }, "select cursor, synced_at from sync_cursor_state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, edge := range []struct {
				valid time.Time
				step  time.Duration
				zone  *time.Location
			}{
				{time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), -time.Nanosecond, time.FixedZone("east", 3600)},
				{time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC), time.Nanosecond, time.FixedZone("west", -3600)},
			} {
				now = edge.valid
				if err := tc.set("prior"); err != nil {
					t.Fatal(err)
				}
				now = edge.valid.Add(edge.step).In(edge.zone)
				if err := tc.set("replacement"); err == nil {
					t.Fatalf("accepted out-of-range UTC timestamp %v", now.UTC())
				}
				var value, stamp string
				if err := db.QueryRowContext(ctx, tc.query).Scan(&value, &stamp); err != nil {
					t.Fatal(err)
				}
				if value != "prior" || stamp != edge.valid.Format(time.RFC3339Nano) {
					t.Fatalf("stored %q at %q, want prior at %v", value, stamp, edge.valid)
				}
			}
		})
	}
}

func TestSetGetAndStale(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", stateTestURI(filepath.Join(t.TempDir(), "state.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store := NewWithClock(db, func() time.Time { return now })
	if err := store.Set(ctx, "share", "repo", "last_import", "2026-05-01T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := store.Get(ctx, "share", "repo", "last_import")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || rec.Value == "" {
		t.Fatalf("record not found: %+v", rec)
	}
	stale, err := store.IsStale(ctx, "share", "repo", "last_import", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		t.Fatal("fresh record reported stale")
	}
	store.now = func() time.Time { return now.Add(2 * time.Hour) }
	stale, err = store.IsStale(ctx, "share", "repo", "last_import", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !stale {
		t.Fatal("old record reported fresh")
	}
}

func TestScopedStoreSetGetAndStale(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", stateTestURI(filepath.Join(t.TempDir(), "scoped.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureScopedSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store := NewScopedWithClock(db, func() time.Time { return now })
	if err := store.Set(ctx, "share:last_import_at", "2026-05-01T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := store.Get(ctx, "share:last_import_at")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || rec.Cursor == "" {
		t.Fatalf("record not found: %+v", rec)
	}
	stale, err := store.IsStale(ctx, "share:last_import_at", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		t.Fatal("fresh scoped record reported stale")
	}
	store.now = func() time.Time { return now.Add(2 * time.Hour) }
	stale, err = store.IsStale(ctx, "share:last_import_at", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !stale {
		t.Fatal("old scoped record reported fresh")
	}
}

func TestCursorStoreSetGetAndStale(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", stateTestURI(filepath.Join(t.TempDir(), "cursor.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureCursorSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store := NewCursorWithClock(db, func() time.Time { return now })
	if err := store.Set(ctx, "share", "manifest", "generated_at", "2026-05-01T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := store.Get(ctx, "share", "manifest", "generated_at")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || rec.Cursor == "" {
		t.Fatalf("record not found: %+v", rec)
	}
	stale, err := store.IsStale(ctx, "share", "manifest", "generated_at", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		t.Fatal("fresh cursor record reported stale")
	}
	store.now = func() time.Time { return now.Add(2 * time.Hour) }
	stale, err = store.IsStale(ctx, "share", "manifest", "generated_at", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !stale {
		t.Fatal("old cursor record reported fresh")
	}
}

func TestStateSchemasCoexistInOneDatabase(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", stateTestURI(filepath.Join(t.TempDir(), "state.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := EnsureScopedSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := EnsureCursorSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	source, entityType, entityID := ManifestKey("share")
	if source != "share" || entityType != "manifest" || entityID != "generated_at" {
		t.Fatalf("manifest key = %q, %q, %q", source, entityType, entityID)
	}
	store := New(db)
	scoped := NewScoped(db)
	cursor := NewCursor(db)
	if err := store.Set(ctx, source, entityType, entityID, "value"); err != nil {
		t.Fatal(err)
	}
	if err := scoped.Set(ctx, "share:last_import_at", "scoped-cursor"); err != nil {
		t.Fatal(err)
	}
	if err := cursor.Set(ctx, "share", "manifest", "generated_at", "cursor"); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := store.Get(ctx, source, entityType, entityID); err != nil || !ok || rec.SourceName != "share" || rec.EntityType != "manifest" || rec.EntityID != "generated_at" || rec.Value != "value" {
		t.Fatalf("manifest record = %+v ok=%v err=%v", rec, ok, err)
	}
	if rec, ok, err := scoped.Get(ctx, "share:last_import_at"); err != nil || !ok || rec.Scope != "share:last_import_at" || rec.Cursor != "scoped-cursor" {
		t.Fatalf("scoped record = %+v ok=%v err=%v", rec, ok, err)
	}
	if rec, ok, err := cursor.Get(ctx, "share", "manifest", "generated_at"); err != nil || !ok || rec.Source != "share" || rec.EntityType != "manifest" || rec.EntityID != "generated_at" || rec.Cursor != "cursor" {
		t.Fatalf("cursor record = %+v ok=%v err=%v", rec, ok, err)
	}
}

func TestMappedStoresUseExistingSyncStateTables(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", stateTestURI(filepath.Join(t.TempDir(), "mapped.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `
create table discrawl_state(scope text primary key, cursor text not null, updated_at text not null);
create table notcrawl_state(source text not null, kind text not null, entity text not null, cursor text not null, synced_at text not null, primary key(source, kind, entity));
`); err != nil {
		t.Fatal(err)
	}
	scoped, err := NewScopedMapped(db, ScopedMapping{Table: "discrawl_state", Scope: "scope", Cursor: "cursor", UpdatedAt: "updated_at"})
	if err != nil {
		t.Fatal(err)
	}
	if err := scoped.Set(ctx, "sync:last", "123"); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := scoped.Get(ctx, "sync:last"); err != nil || !ok || rec.Cursor != "123" {
		t.Fatalf("mapped scoped record = %+v ok=%v err=%v", rec, ok, err)
	}

	cursor, err := NewCursorMapped(db, CursorMapping{Table: "notcrawl_state", Source: "source", EntityType: "kind", EntityID: "entity", Cursor: "cursor", SyncedAt: "synced_at"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cursor.Set(ctx, "api", "page", "one", "done"); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := cursor.Get(ctx, "api", "page", "one"); err != nil || !ok || rec.Cursor != "done" {
		t.Fatalf("mapped cursor record = %+v ok=%v err=%v", rec, ok, err)
	}
	if _, err := NewScopedMapped(db, ScopedMapping{Table: `bad"table`, Scope: "scope", Cursor: "cursor", UpdatedAt: "updated_at"}); err == nil {
		t.Fatal("unsafe mapped identifier should fail")
	}
}

func TestMappedStoresRejectOverlappingColumns(t *testing.T) {
	if _, err := NewScopedMapped(nil, ScopedMapping{Table: "s", Scope: "key", Cursor: "KEY", UpdatedAt: "at"}); err == nil {
		t.Fatal("scope and cursor accepted the same SQLite column")
	}
	if _, err := NewCursorMapped(nil, CursorMapping{Table: "s", Source: "source", EntityType: "type", EntityID: "id", Cursor: "at", SyncedAt: "At"}); err == nil {
		t.Fatal("cursor and timestamp accepted the same SQLite column")
	}
	// Table and column namespaces are separate; non-ASCII identifier letters are case-sensitive.
	if _, err := NewScopedMapped(nil, ScopedMapping{Table: "scope", Scope: "scope", Cursor: "Ä", UpdatedAt: "ä"}); err != nil {
		t.Fatalf("distinct SQLite columns: %v", err)
	}
}

func TestMappedReadsReportMissingColumns(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `create table records (s, kind, id, at);
		insert into records values ('scope','item','one','2026-01-02T03:04:05Z')`); err != nil {
		t.Fatal(err)
	}
	scoped, err := NewScopedMapped(db, ScopedMapping{Table: "records", Scope: "s", Cursor: "missing", UpdatedAt: "at"})
	if err != nil {
		t.Fatal(err)
	}
	if row, found, err := scoped.Get(ctx, "scope"); err == nil || found {
		t.Errorf("read missing scoped cursor = %#v, %t, %v", row, found, err)
	}
	cursor, err := NewCursorMapped(db, CursorMapping{Table: "records", Source: "s", EntityType: "kind", EntityID: "id", Cursor: "missing", SyncedAt: "at"})
	if err != nil {
		t.Fatal(err)
	}
	if row, found, err := cursor.Get(ctx, "scope", "item", "one"); err == nil || found {
		t.Errorf("read missing entity cursor = %#v, %t, %v", row, found, err)
	}
}

func TestMaximumCursorAge(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	updated := time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)
	now := updated
	s := NewWithClock(db, func() time.Time { return now })
	if err := s.Set(ctx, "source", "item", "id", "value"); err != nil {
		t.Fatal(err)
	}
	const maxAge time.Duration = 1<<63 - 1
	deadline := updated.Add(maxAge)
	for _, tc := range []struct {
		at    time.Time
		stale bool
	}{
		{deadline.Add(-time.Nanosecond), false},
		{deadline, false},
		{deadline.Add(time.Nanosecond), true},
		{updated.AddDate(400, 0, 0), true},
	} {
		now = tc.at
		got, err := s.IsStale(ctx, "source", "item", "id", maxAge)
		if err != nil || got != tc.stale {
			t.Errorf("stale at %s = %t, %v; want %t", now, got, err, tc.stale)
		}
	}
}

func TestMappedRowIDFieldsMustBeDeclared(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `
		create table records(id integer primary key, rowid text, at text);
		create temp table records(id integer primary key, at text);
		insert into temp.records values(2,'sentinel');
	`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"RoWiD", "_rowid_", "OID"} {
		s, err := NewScopedMapped(conn, ScopedMapping{"records", "id", name, "at"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Set(ctx, "1", "2"); err == nil {
			t.Fatalf("accepted hidden %s", name)
		}
		if _, ok, err := s.Get(ctx, "absent"); ok || err == nil {
			t.Fatalf("read hidden %s = %t, %v", name, ok, err)
		}
	}
	var at string
	if err := conn.QueryRowContext(ctx, "select at from temp.records where id=2").Scan(&at); err != nil || at != "sentinel" {
		t.Fatalf("unrelated row = %q, %v", at, err)
	}
	if _, err := conn.ExecContext(ctx, `
		drop table temp.records;
		create trigger ignore_duplicate before update on records when old.rowid=new.rowid begin select raise(ignore); end;
		begin immediate;
	`); err != nil {
		t.Fatal(err)
	}
	s, err := NewScopedMapped(conn, ScopedMapping{"records", "id", "ROWID", "at"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Set(ctx, "1", "cursor"); err != nil {
			t.Fatal(err)
		}
	}
	if r, ok, err := s.Get(ctx, "1"); err != nil || !ok || r.Cursor != "cursor" {
		t.Fatalf("declared rowid = %+v, %t, %v", r, ok, err)
	}
	if _, err := conn.ExecContext(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Get(ctx, "1"); ok || err != nil {
		t.Fatalf("rolled-back cursor = %t, %v", ok, err)
	}
}

func TestMappedEntityRowIDFields(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		create table records(s,k,i,oid,at,primary key(s,k,i));
		create table hidden(s,k,i,at,primary key(s,k,i));
	`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"records", "hidden"} {
		s, err := NewCursorMapped(db, CursorMapping{table, "s", "k", "i", "OID", "at"})
		if err != nil {
			t.Fatal(err)
		}
		err = s.Set(ctx, "source", "kind", "id", "2")
		if table == "hidden" {
			if err == nil {
				t.Fatal("wrote implicit cursor")
			}
			if _, ok, err := s.Get(ctx, "source", "kind", "id"); err == nil || ok {
				t.Fatalf("read implicit cursor = %t, %v", ok, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if r, ok, err := s.Get(ctx, "source", "kind", "id"); err != nil || !ok || r.Cursor != "2" {
			t.Fatalf("declared cursor = %+v, %t, %v", r, ok, err)
		}
	}
}

func TestDefaultAdapterSetNeedsNoSelect(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := EnsureScopedSchema(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if err := EnsureCursorSchema(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		return raw.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, _, _, _, _ string) sqlite.AuthorizerReturnCode {
			if action == sqlite.AuthSelect {
				return sqlite.AuthorizerDeny
			}
			return sqlite.AuthorizerOK
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := NewScoped(conn).Set(ctx, "s", "first"); err != nil {
		t.Error(err)
	}
	if err := NewCursor(conn).Set(ctx, "s", "k", "i", "second"); err != nil {
		t.Error(err)
	}
}

func TestEnsureSchemaOwnsPersistentIndex(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		table, stamp string
		ensure       func(context.Context, execQuerier) error
	}{
		{"sync_state", "updated_at", EnsureSchema},
		{"sync_scoped_state", "updated_at", EnsureScopedSchema},
		{"sync_cursor_state", "synced_at", EnsureCursorSchema},
	} {
		for _, shadowColumn := range []string{tc.stamp, "other"} {
			t.Run(tc.table+"/"+shadowColumn, func(t *testing.T) {
				db, err := sql.Open("sqlite", stateTestURI(filepath.Join(t.TempDir(), "state.db")))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				conn, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if _, err := conn.ExecContext(ctx, "create temp table "+tc.table+"("+shadowColumn+" text)"); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := tc.ensure(ctx, conn); err != nil {
						t.Fatal(err)
					}
				}
				index := "idx_" + tc.table + "_" + tc.stamp
				for _, schema := range []string{"main", "temp"} {
					var found bool
					query := "select exists(select 1 from " + schema + ".sqlite_schema where type='index' and name=? and tbl_name=?)"
					if err := conn.QueryRowContext(ctx, query, index, tc.table).Scan(&found); err != nil {
						t.Fatal(err)
					}
					if found != (schema == "main") {
						t.Errorf("%s.%s exists = %v", schema, index, found)
					}
				}
			})
		}
	}
}
