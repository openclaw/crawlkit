package state

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/openclaw/crawlkit/internal/sqlident"
)

const ScopedSchema = `
create table if not exists sync_scoped_state (
  scope text primary key,
  cursor text not null,
  updated_at text not null
);
create index if not exists main.idx_sync_scoped_state_updated_at on sync_scoped_state(updated_at desc);
`

const CursorSchema = `
create table if not exists sync_cursor_state (
  source text not null,
  entity_type text not null,
  entity_id text not null,
  cursor text not null,
  synced_at text not null,
  primary key (source, entity_type, entity_id)
);
create index if not exists main.idx_sync_cursor_state_synced_at on sync_cursor_state(synced_at desc);
`

type ScopedStore struct {
	db       execQuerier
	now      func() time.Time
	mapping  ScopedMapping
	declared string
}

type ScopedMapping struct {
	Table     string
	Scope     string
	Cursor    string
	UpdatedAt string
}

type ScopedRecord struct {
	Scope     string    `json:"scope"`
	Cursor    string    `json:"cursor"`
	UpdatedAt time.Time `json:"updated_at"`
}

type CursorStore struct {
	db       execQuerier
	now      func() time.Time
	mapping  CursorMapping
	declared string
}

type CursorMapping struct {
	Table      string
	Source     string
	EntityType string
	EntityID   string
	Cursor     string
	SyncedAt   string
}

type CursorRecord struct {
	Source     string    `json:"source"`
	EntityType string    `json:"entity_type"`
	EntityID   string    `json:"entity_id"`
	Cursor     string    `json:"cursor"`
	SyncedAt   time.Time `json:"synced_at"`
}

func EnsureScopedSchema(ctx context.Context, db execQuerier) error {
	if _, err := db.ExecContext(ctx, ScopedSchema); err != nil {
		return fmt.Errorf("ensure scoped sync state schema: %w", err)
	}
	return nil
}

func EnsureCursorSchema(ctx context.Context, db execQuerier) error {
	if _, err := db.ExecContext(ctx, CursorSchema); err != nil {
		return fmt.Errorf("ensure cursor sync state schema: %w", err)
	}
	return nil
}

func NewScoped(db execQuerier) *ScopedStore {
	return NewScopedWithClock(db, nil)
}

func NewScopedWithClock(db execQuerier, now func() time.Time) *ScopedStore {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &ScopedStore{db: db, now: now, mapping: defaultScopedMapping()}
}

// NewScopedMapped maps explicitly declared table columns. For an INTEGER PRIMARY KEY,
// use the declared name. An explicitly declared column named rowid is also valid.
func NewScopedMapped(db execQuerier, mapping ScopedMapping) (*ScopedStore, error) {
	mapping, err := normalizeScopedMapping(mapping)
	if err != nil {
		return nil, err
	}
	return &ScopedStore{db: db, now: func() time.Time { return time.Now().UTC() }, mapping: mapping, declared: declaredRowIDFields(mapping.Table, mapping.Scope, mapping.Cursor, mapping.UpdatedAt)}, nil
}

func (s *ScopedStore) Set(ctx context.Context, scope, cursor string) error {
	updatedAt, err := stateTimestamp(s.now())
	if err != nil {
		return err
	}
	m := s.mapping
	query := fmt.Sprintf(`
insert into %s(%s, %s, %s)
%s
on conflict(%s) do update set
  %s = excluded.%s,
  %s = excluded.%s
`, quote(m.Table), quote(m.Scope), quote(m.Cursor), quote(m.UpdatedAt), mappedValues("?, ?, ?", s.declared), quote(m.Scope), quote(m.Cursor), quote(m.Cursor), quote(m.UpdatedAt), quote(m.UpdatedAt))
	_, err = s.db.ExecContext(ctx, query, scope, cursor, updatedAt)
	if err != nil {
		return fmt.Errorf("set scoped sync state: %w", err)
	}
	return nil
}

func (s *ScopedStore) Get(ctx context.Context, scope string) (ScopedRecord, bool, error) {
	var rec ScopedRecord
	var updatedAt string
	m := s.mapping
	query := fmt.Sprintf("select st.%s, st.%s, st.%s from %s as st where st.%s = ?%s", quote(m.Scope), quote(m.Cursor), quote(m.UpdatedAt), quote(m.Table), quote(m.Scope), s.declared)
	err := s.db.QueryRowContext(ctx, query, scope).Scan(&rec.Scope, &rec.Cursor, &updatedAt)
	if err == sql.ErrNoRows {
		return ScopedRecord{}, false, nil
	}
	if err != nil {
		return ScopedRecord{}, false, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return ScopedRecord{}, false, fmt.Errorf("parse scoped sync state updated_at: %w", err)
	}
	rec.UpdatedAt = parsed
	return rec, true, nil
}

func (s *ScopedStore) IsStale(ctx context.Context, scope string, maxAge time.Duration) (bool, error) {
	rec, ok, err := s.Get(ctx, scope)
	if err != nil {
		return false, err
	}
	return recordIsStale(ok, rec.UpdatedAt, maxAge, s.now), nil
}

func NewCursor(db execQuerier) *CursorStore {
	return NewCursorWithClock(db, nil)
}

func NewCursorWithClock(db execQuerier, now func() time.Time) *CursorStore {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &CursorStore{db: db, now: now, mapping: defaultCursorMapping()}
}

// NewCursorMapped maps explicitly declared table columns. For an INTEGER PRIMARY KEY,
// use the declared name. An explicitly declared column named rowid is also valid.
func NewCursorMapped(db execQuerier, mapping CursorMapping) (*CursorStore, error) {
	mapping, err := normalizeCursorMapping(mapping)
	if err != nil {
		return nil, err
	}
	return &CursorStore{db: db, now: func() time.Time { return time.Now().UTC() }, mapping: mapping, declared: declaredRowIDFields(mapping.Table, mapping.Source, mapping.EntityType, mapping.EntityID, mapping.Cursor, mapping.SyncedAt)}, nil
}

func (s *CursorStore) Set(ctx context.Context, source, entityType, entityID, cursor string) error {
	syncedAt, err := stateTimestamp(s.now())
	if err != nil {
		return err
	}
	m := s.mapping
	query := fmt.Sprintf(`
insert into %s(%s, %s, %s, %s, %s)
%s
on conflict(%s, %s, %s) do update set
  %s = excluded.%s,
  %s = excluded.%s
`, quote(m.Table), quote(m.Source), quote(m.EntityType), quote(m.EntityID), quote(m.Cursor), quote(m.SyncedAt), mappedValues("?, ?, ?, ?, ?", s.declared), quote(m.Source), quote(m.EntityType), quote(m.EntityID), quote(m.Cursor), quote(m.Cursor), quote(m.SyncedAt), quote(m.SyncedAt))
	_, err = s.db.ExecContext(ctx, query, source, entityType, entityID, cursor, syncedAt)
	if err != nil {
		return fmt.Errorf("set cursor sync state: %w", err)
	}
	return nil
}

func (s *CursorStore) Get(ctx context.Context, source, entityType, entityID string) (CursorRecord, bool, error) {
	var rec CursorRecord
	var syncedAt string
	m := s.mapping
	query := fmt.Sprintf("select st.%s, st.%s, st.%s, st.%s, st.%s from %s as st where st.%s = ? and st.%s = ? and st.%s = ?%s", quote(m.Source), quote(m.EntityType), quote(m.EntityID), quote(m.Cursor), quote(m.SyncedAt), quote(m.Table), quote(m.Source), quote(m.EntityType), quote(m.EntityID), s.declared)
	err := s.db.QueryRowContext(ctx, query, source, entityType, entityID).Scan(&rec.Source, &rec.EntityType, &rec.EntityID, &rec.Cursor, &syncedAt)
	if err == sql.ErrNoRows {
		return CursorRecord{}, false, nil
	}
	if err != nil {
		return CursorRecord{}, false, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, syncedAt)
	if err != nil {
		return CursorRecord{}, false, fmt.Errorf("parse cursor sync state synced_at: %w", err)
	}
	rec.SyncedAt = parsed
	return rec, true, nil
}

func (s *CursorStore) IsStale(ctx context.Context, source, entityType, entityID string, maxAge time.Duration) (bool, error) {
	rec, ok, err := s.Get(ctx, source, entityType, entityID)
	if err != nil {
		return false, err
	}
	return recordIsStale(ok, rec.SyncedAt, maxAge, s.now), nil
}

func defaultScopedMapping() ScopedMapping {
	return ScopedMapping{Table: "sync_scoped_state", Scope: "scope", Cursor: "cursor", UpdatedAt: "updated_at"}
}

func normalizeScopedMapping(mapping ScopedMapping) (ScopedMapping, error) {
	if mapping == (ScopedMapping{}) {
		mapping = defaultScopedMapping()
	}
	if err := validateIdentifiers(mapping.Table, mapping.Scope, mapping.Cursor, mapping.UpdatedAt); err != nil {
		return ScopedMapping{}, err
	}
	return mapping, nil
}

func defaultCursorMapping() CursorMapping {
	return CursorMapping{Table: "sync_cursor_state", Source: "source", EntityType: "entity_type", EntityID: "entity_id", Cursor: "cursor", SyncedAt: "synced_at"}
}

func normalizeCursorMapping(mapping CursorMapping) (CursorMapping, error) {
	if mapping == (CursorMapping{}) {
		mapping = defaultCursorMapping()
	}
	if err := validateIdentifiers(mapping.Table, mapping.Source, mapping.EntityType, mapping.EntityID, mapping.Cursor, mapping.SyncedAt); err != nil {
		return CursorMapping{}, err
	}
	return mapping, nil
}

func validateIdentifiers(values ...string) error {
	columns := make(map[string]bool, len(values))
	for i, value := range values {
		if _, err := sqlident.Quote(value); err != nil {
			return fmt.Errorf("invalid sync state identifier %q", value)
		}
		if i == 0 { // Table names occupy a separate namespace.
			continue
		}
		key := sqlident.Key(value)
		if columns[key] {
			return fmt.Errorf("duplicate sync state column %q", value)
		}
		columns[key] = true
	}
	return nil
}

func mappedValues(params, declared string) string {
	if declared == "" {
		return "values (" + params + ")"
	}
	return "select " + params + " where 1" + declared
}

// SQLite accepts hidden rowid aliases as ordinary SELECT and INSERT targets.
// JOIN USING resolves declared column names at prepare time. The empty join
// adds no rows and binds the check to the very statement that uses the table.
func declaredRowIDFields(table string, columns ...string) string {
	var names, projected []string
	for _, column := range columns {
		switch sqlident.Key(column) {
		case "rowid", "_rowid_", "oid":
			names = append(names, quote(column))
			projected = append(projected, "null as "+quote(column))
		}
	}
	if len(names) == 0 {
		return ""
	}
	return " and not exists (select 1 from " + quote(table) + " join (select " +
		strings.Join(projected, ", ") + ") using (" + strings.Join(names, ", ") + ") where 0)"
}

func quote(value string) string {
	return `"` + value + `"`
}
