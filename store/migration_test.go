package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"modernc.org/sqlite"
)

func TestMigrateRollbackAndRetry(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "migration.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	problem := errors.New("failed after DDL")
	apply := func(tx *sql.Tx, current int) error {
		if current != 0 {
			t.Fatalf("starting version = %d", current)
		}
		_, err := tx.ExecContext(ctx, "create table items(value); insert into items values(1)")
		return err
	}
	if err := st.Migrate(ctx, 2, func(tx *sql.Tx, version int) error {
		if err := apply(tx, version); err != nil {
			return err
		}
		return problem
	}); !errors.Is(err, problem) {
		t.Fatalf("callback error: %v", err)
	}
	if got, err := st.SchemaVersion(ctx); err != nil || got != 0 {
		t.Fatalf("rolled-back version = %d, %v", got, err)
	}
	var count int
	if err := st.DB().QueryRowContext(ctx, "select count(*) from main.sqlite_schema where name='items'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("rolled-back table = %d, %v", count, err)
	}
	if err := st.Migrate(ctx, 2, apply); err != nil {
		t.Fatal(err)
	}
	unexpected := func(*sql.Tx, int) error { t.Fatal("unexpected callback"); return nil }
	if err := st.Migrate(ctx, 2, unexpected); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx, 1, unexpected); err == nil {
		t.Fatal("accepted stale migration")
	}
	if err := st.Migrate(ctx, 0, unexpected); err == nil {
		t.Fatal("accepted zero target")
	}
	if err := st.Migrate(ctx, 3, nil); err == nil {
		t.Fatal("accepted missing callback")
	}
	if got, err := st.SchemaVersion(ctx); err != nil || got != 2 {
		t.Fatalf("version = %d, %v", got, err)
	}
	if err := st.DB().QueryRowContext(ctx, "select count(*) from items").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rows = %d, %v", count, err)
	}
}

func TestConcurrentMigrateRechecksVersion(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "concurrent.db")
	first, err := Open(ctx, Options{Path: path, Schema: "create table effects(v integer)"})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	started := make(chan struct{})
	conn, err := second.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var signal sync.Once
	err = conn.Raw(func(raw any) error {
		return raw.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, operation, _, _, _ string) sqlite.AuthorizerReturnCode {
			if action == sqlite.AuthTransaction && operation == "BEGIN" {
				signal.Do(func() { close(started) })
			}
			return sqlite.AuthorizerOK
		})
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- first.Migrate(ctx, 3, func(tx *sql.Tx, current int) error {
			close(entered)
			<-release
			_, err := tx.ExecContext(ctx, "insert into effects values(3)")
			return err
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("first migration did not reach callback: %v", err)
	}
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- second.Migrate(ctx, 2, func(tx *sql.Tx, current int) error {
			_, err := tx.ExecContext(ctx, "insert into effects values(2)")
			return err
		})
	}()
	select {
	case <-started:
	case err := <-secondDone:
		close(release)
		<-done
		t.Fatalf("second migration did not start a transaction: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err == nil || !strings.Contains(err.Error(), "newer than supported") {
		t.Fatalf("older migration returned %v", err)
	}
	var count, value int
	if err := second.DB().QueryRowContext(ctx, "select count(*), max(v) from effects").Scan(&count, &value); err != nil || count != 1 || value != 3 {
		t.Fatalf("effects = %d, %d, %v", count, value, err)
	}
}

func TestMigrateRollsBackWhenMarkerWriteIsIgnored(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "ignored.db"), Schema: `
		create table schema_migrations(version integer not null);
		insert into schema_migrations values(1);
		create trigger ignore_marker before insert on schema_migrations begin select raise(ignore); end;
		create table staged(v);
	`})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.Migrate(ctx, 2, func(tx *sql.Tx, current int) error {
		_, err := tx.ExecContext(ctx, "insert into staged values(2)")
		return err
	})
	if err == nil {
		t.Error("accepted ignored version marker")
	}
	var rows int
	if err := st.DB().QueryRow("select count(*) from staged").Scan(&rows); err != nil || rows != 0 {
		t.Errorf("partial migration = %d, %v", rows, err)
	}
	if version, err := st.SchemaVersion(ctx); err != nil || version != 1 {
		t.Errorf("stored version = %d, %v", version, err)
	}
}

func TestMigrateDetectsImplicitRollback(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "rollback.db"), Schema: `
		create table seen(n integer unique on conflict rollback);
		insert into seen values(1);
	`})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.Migrate(ctx, 2, func(tx *sql.Tx, prior int) error {
		if _, err := tx.ExecContext(ctx, "create table contents(value)"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "insert into seen values(1)"); err == nil {
			t.Fatal("expected duplicate")
		}
		return nil
	})
	if err == nil {
		t.Fatal("accepted a rolled-back migration")
	}
	if n, err := st.SchemaVersion(ctx); err != nil || n != 0 {
		t.Errorf("marker after rollback = %d, %v", n, err)
	}
	var retried bool
	err = st.Migrate(ctx, 2, func(tx *sql.Tx, prior int) error {
		retried = true
		_, err := tx.ExecContext(ctx, "create table contents(value)")
		return err
	})
	if err != nil || !retried {
		t.Fatalf("retry = %t, %v", retried, err)
	}
}

func TestMigrateRequiresVersionTable(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "view.db"), Schema: `
		create table backing(version integer);
		create view schema_migrations as select version from backing;
		create trigger put_marker instead of insert on schema_migrations begin insert into backing values(new.version); end;
		create trigger clear_marker instead of delete on schema_migrations begin delete from backing; end;
	`})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var called bool
	err = st.Migrate(ctx, 2, func(*sql.Tx, int) error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("accepted version view: callback=%t, error=%v", called, err)
	}
	var n int
	if err := st.DB().QueryRow("select count(*) from backing").Scan(&n); err != nil || n != 0 {
		t.Fatalf("view writes = %d, %v", n, err)
	}
}
