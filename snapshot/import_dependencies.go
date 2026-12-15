package snapshot

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/openclaw/crawlkit/internal/sqlident"
)

type tableImportWork struct {
	table TableManifest
	mode  TableImportMode
	files []FileManifest
}

func prepareIncrementalWork(plan ImportPlan, current map[string]TableManifest) ([]tableImportWork, error) {
	work := make([]tableImportWork, 0, len(plan.Tables))
	for _, planned := range plan.Tables {
		switch planned.Mode {
		case TableImportSkip:
			continue
		case TableImportReplace, TableImportFiles:
		default:
			return nil, fmt.Errorf("unknown table import mode %q for %s", planned.Mode, planned.Table.Name)
		}
		table, ok := current[planned.Table.Name]
		if !ok {
			return nil, fmt.Errorf("planned table %q is not in the current manifest", planned.Table.Name)
		}
		// Plans select work; only Current supplies its authoritative metadata.
		planned.Table = table
		if planned.Mode == TableImportFiles {
			var err error
			table, err = selectImportFiles(planned)
			if err != nil {
				return nil, err
			}
		}
		files, err := importFileManifests(table)
		if err != nil {
			return nil, err
		}
		// Own the operative file slices so hooks cannot change the validated
		// selection through caller inputs. Keep legacy metadata genuinely absent.
		table.File = ""
		table.Files = fileManifestPaths(files)
		if len(table.FileManifests) > 0 {
			table.FileManifests = files
		} else {
			table.FileManifests = nil
		}
		work = append(work, tableImportWork{table: table, mode: planned.Mode, files: files})
	}
	return work, nil
}

// Generic DELETE and INSERT OR REPLACE can change rows in tables omitted by
// an incremental plan. Inspect the destination before any caller hooks mutate it.
// Dependency-aware custom callbacks retain responsibility for their own writes.
func checkIncrementalDependencies(ctx context.Context, tx *sql.Tx, work []tableImportWork, opts IncrementalImportOptions) error {
	type target struct {
		name         string
		main, shadow bool
		dependency   error
	}
	targets := make(map[string]*target)
	var ordered []*target
	for _, item := range work {
		generic := false
		switch item.mode {
		case TableImportReplace:
			generic = opts.DeleteTable == nil || (opts.ImportRow == nil && len(item.files) > 0)
		case TableImportFiles:
			generic = opts.ImportRow == nil && len(item.files) > 0
		default:
			return fmt.Errorf("unknown table import mode %q for %s", item.mode, item.table.Name)
		}
		key := sqlident.Key(item.table.Name)
		if generic && targets[key] == nil {
			t := &target{name: item.table.Name}
			targets[key] = t
			ordered = append(ordered, t)
		}
	}
	if len(ordered) == 0 {
		return nil
	}

	// SQLite resolves identifiers using ASCII folding even if an application
	// installs a different NOCASE collation for text values. Read the catalog
	// once and match its identifier fields using that same folding.
	rows, err := tx.QueryContext(ctx, `select 'main', name, '', '' from main.sqlite_schema where type='table'
union all select 'shadow', name, '', '' from temp.sqlite_schema where type in ('table','view')
union all select 'foreign key', f."table", s.name, f."on_delete"
from main.sqlite_schema as s, pragma_foreign_key_list(s.name, 'main') as f
where s.type='table' and f."on_delete" in ('CASCADE','SET NULL','SET DEFAULT')
union all select 'trigger', tbl_name, name, '' from main.sqlite_schema where type='trigger'
union all select 'trigger', tbl_name, name, '' from temp.sqlite_schema where type='trigger'`)
	if err != nil {
		return fmt.Errorf("inspect incremental dependencies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name, related, action string
		if err := rows.Scan(&kind, &name, &related, &action); err != nil {
			return fmt.Errorf("inspect incremental dependency: %w", err)
		}
		t := targets[sqlident.Key(name)]
		if t == nil {
			continue
		}
		switch kind {
		case "main":
			t.main = true
		case "shadow":
			t.shadow = true
		case "foreign key":
			if t.dependency == nil {
				t.dependency = fmt.Errorf("incremental table %s has unsupported ON DELETE %s dependency from %s; use dependency-aware custom callbacks", t.name, action, related)
			}
		case "trigger":
			if t.dependency == nil {
				t.dependency = fmt.Errorf("incremental table %s has unsupported trigger %s; use dependency-aware custom callbacks", t.name, related)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("inspect incremental dependencies: %w", err)
	}
	for _, t := range ordered {
		if !t.main || t.shadow {
			return fmt.Errorf("incremental table %s requires an unshadowed main-schema table or dependency-aware custom callbacks", t.name)
		}
		if t.dependency != nil {
			return t.dependency
		}
	}
	return nil
}
