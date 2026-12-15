package snapshot

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openclaw/crawlkit/store"
)

func TestExportImportTablesWithFilter(t *testing.T) {
	ctx := context.Background()
	src, err := store.Open(ctx, store.Options{
		Path: filepath.Join(t.TempDir(), "src.db"),
		Schema: `
create table messages(id text primary key, guild_id text not null, body text not null);
create table sync_state(source_name text, entity_type text, entity_id text, value text, updated_at text, primary key(source_name, entity_type, entity_id));
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	mustExec(t, src.DB(), `insert into messages(id, guild_id, body) values('1', 'guild', 'hello')`)
	mustExec(t, src.DB(), `insert into messages(id, guild_id, body) values('2', '@me', 'private')`)
	mustExec(t, src.DB(), `insert into sync_state(source_name, entity_type, entity_id, value, updated_at) values('api', 'cursor', 'x', '1', 'now')`)

	root := t.TempDir()
	manifest, err := Export(ctx, ExportOptions{
		DB:      src.DB(),
		RootDir: root,
		Tables:  []string{"messages", "sync_state"},
		Now:     func() time.Time { return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC) },
		Filter: func(table string, row map[string]any) (bool, error) {
			return !(table == "messages" && row["guild_id"] == "@me"), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Tables) != 2 || manifest.Tables[0].Rows != 1 {
		t.Fatalf("manifest = %+v", manifest)
	}

	dst, err := store.Open(ctx, store.Options{
		Path: filepath.Join(t.TempDir(), "dst.db"),
		Schema: `
create table messages(id text primary key, guild_id text not null, body text not null);
create table sync_state(source_name text, entity_type text, entity_id text, value text, updated_at text, primary key(source_name, entity_type, entity_id));
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if _, err := Import(ctx, ImportOptions{DB: dst.DB(), RootDir: root}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := dst.DB().QueryRowContext(ctx, `select group_concat(id || ':' || guild_id || ':' || body, ',') from (select * from messages order by id)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "1:guild:hello" {
		t.Fatalf("exported messages = %q", got)
	}
	if err := dst.DB().QueryRowContext(ctx, `select group_concat(source_name || ':' || entity_type || ':' || entity_id || ':' || value || ':' || updated_at, ',') from sync_state`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "api:cursor:x:1:now" {
		t.Fatalf("exported sync state = %q", got)
	}
}

func TestImportStopsShardCallbacksWhenFilterCancels(t *testing.T) {
	const schema = "create table things(id integer primary key);"
	src := exportTestDB(t, schema+"insert into things values(1),(2),(3)")
	root := t.TempDir()
	manifest, err := Export(t.Context(), ExportOptions{DB: src, RootDir: root, Tables: []string{"things"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, incremental := range []bool{false, true} {
		for _, keep := range []bool{false, true} {
			t.Run(fmt.Sprintf("incremental=%t/keep=%t", incremental, keep), func(t *testing.T) {
				db := exportTestDB(t, schema+"insert into things values(99)")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				filters, writes := 0, 0
				filter := func(string, map[string]any) (bool, error) {
					filters++
					cancel()
					return keep, nil
				}
				write := func(context.Context, *sql.Tx, string, map[string]any) error {
					writes++
					return nil
				}
				var err error
				if incremental {
					_, _, err = ImportIncremental(ctx, IncrementalImportOptions{
						DB: db, RootDir: root, Current: manifest, Previous: Manifest{Version: manifest.Version},
						Filter: filter, ImportRow: write,
					})
				} else {
					_, err = Import(ctx, ImportOptions{DB: db, RootDir: root, Filter: filter, ImportRow: write})
				}
				if !errors.Is(err, context.Canceled) || filters != 1 || writes != 0 {
					t.Errorf("import returned %v with %d filter and %d write calls", err, filters, writes)
				}
				var rows string
				if err := db.QueryRow("select coalesce(group_concat(id), '') from things").Scan(&rows); err != nil || rows != "99" {
					t.Errorf("after canceled import rows = %q, err = %v", rows, err)
				}
			})
		}
	}
}

func TestImportPreservesLiteralDeleteTableNames(t *testing.T) {
	for _, table := range []string{" messages", "messages "} {
		for _, explicit := range []bool{false, true} {
			for _, custom := range []bool{false, true} {
				t.Run(fmt.Sprintf("%q/explicit=%t/custom=%t", table, explicit, custom), func(t *testing.T) {
					ctx := context.Background()
					dst, err := store.Open(ctx, store.Options{
						Path: filepath.Join(t.TempDir(), "dst.db"),
						Schema: `create table messages(id text primary key);
create table ` + store.QuoteIdent(table) + `(id text primary key);`,
					})
					if err != nil {
						t.Fatal(err)
					}
					defer dst.Close()
					mustExec(t, dst.DB(), `insert into messages values ('unrelated')`)
					mustExec(t, dst.DB(), `insert into `+store.QuoteIdent(table)+` values ('stale')`)
					root := t.TempDir()
					writeGzipJSONL(t, filepath.Join(root, "rows.jsonl.gz"), map[string]any{"id": "snapshot"})
					if err := WriteManifest(root, Manifest{Version: 1, Tables: []TableManifest{{
						Name: table, Columns: []string{"id"}, Files: []string{"rows.jsonl.gz"}, Rows: 1,
					}}}); err != nil {
						t.Fatal(err)
					}
					opts := ImportOptions{DB: dst.DB(), RootDir: root}
					if explicit {
						opts.DeleteTables = []string{"", " \t", table}
					}
					if custom {
						opts.DeleteTable = func(ctx context.Context, tx *sql.Tx, name string) error {
							if name != table {
								t.Errorf("delete callback table = %q, want %q", name, table)
							}
							_, err := tx.ExecContext(ctx, "delete from "+store.QuoteIdent(name))
							return err
						}
					}
					if _, err := Import(ctx, opts); err != nil {
						t.Fatal(err)
					}
					for name, want := range map[string]string{table: "snapshot", "messages": "unrelated"} {
						var got string
						if err := dst.DB().QueryRowContext(ctx, "select coalesce(group_concat(id), '') from "+store.QuoteIdent(name)).Scan(&got); err != nil {
							t.Fatal(err)
						}
						if got != want {
							t.Errorf("table %q rows = %q, want %q", name, got, want)
						}
					}
				})
			}
		}
	}
}

func TestExportRejectsUnsafeTablePath(t *testing.T) {
	ctx := context.Background()
	src, err := store.Open(ctx, store.Options{
		Path:   filepath.Join(t.TempDir(), "src.db"),
		Schema: `create table "../escape"(id text primary key);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	root := t.TempDir()
	_, err = Export(ctx, ExportOptions{
		DB:      src.DB(),
		RootDir: root,
		Tables:  []string{"../escape"},
	})
	if err == nil {
		t.Fatal("expected unsafe table path error")
	}
	if _, statErr := os.Stat(filepath.Join(root, "..", "escape")); !os.IsNotExist(statErr) {
		t.Fatalf("unexpected escaped path stat err = %v", statErr)
	}
}

func TestImportRejectsUnsafeFilePath(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		path   func(outside string) string
		legacy bool
	}{
		{name: "parent directory", path: func(string) string { return "../secret.jsonl.gz" }},
		{name: "absolute path", path: func(outside string) string { return outside }},
		{name: "legacy file field", path: func(string) string { return "../secret.jsonl.gz" }, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "snapshot")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(base, "secret.jsonl.gz")
			writeGzipJSONL(t, outside, map[string]any{"id": "leaked", "body": "outside"})
			rel := tc.path(outside)
			table := TableManifest{
				Name:    "things",
				Columns: []string{"id", "body"},
				Rows:    1,
			}
			if tc.legacy {
				table.File = rel
			} else {
				table.Files = []string{rel}
			}
			if err := WriteManifest(root, Manifest{
				Version:     1,
				GeneratedAt: time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC),
				Tables:      []TableManifest{table},
			}); err != nil {
				t.Fatal(err)
			}

			dst := openThingsStore(t, ctx, "dst.db")
			defer dst.Close()
			_, err := Import(ctx, ImportOptions{DB: dst.DB(), RootDir: root})
			if err == nil || !strings.Contains(err.Error(), "not under the snapshot root") {
				t.Fatalf("expected confined import path error, got %v", err)
			}
			var count int
			if err := dst.DB().QueryRowContext(ctx, `select count(*) from things`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("escaped rows imported = %d", count)
			}
		})
	}
}

func TestImportIncrementalRejectsUnsafeFilePath(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	root := filepath.Join(base, "snapshot")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "secret.jsonl.gz")
	writeGzipJSONL(t, outside, map[string]any{"id": "leaked", "body": "outside"})
	current := Manifest{
		Version:     1,
		GeneratedAt: time.Date(2026, 5, 2, 10, 5, 0, 0, time.UTC),
		Tables: []TableManifest{{
			Name:    "things",
			Files:   []string{"../secret.jsonl.gz"},
			Columns: []string{"id", "body"},
			Rows:    1,
		}},
	}
	if err := WriteManifest(root, current); err != nil {
		t.Fatal(err)
	}

	dst := openThingsStore(t, ctx, "dst.db")
	defer dst.Close()
	if _, _, err := ImportIncremental(ctx, IncrementalImportOptions{
		DB:       dst.DB(),
		RootDir:  root,
		Previous: Manifest{Version: 1},
		Current:  current,
	}); err == nil || !strings.Contains(err.Error(), "not under the snapshot root") {
		t.Fatalf("expected confined incremental import path error, got %v", err)
	}
	var count int
	if err := dst.DB().QueryRowContext(ctx, `select count(*) from things`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("escaped rows imported = %d", count)
	}
}

func TestSyncSidecarTreeCopiesFingerprintsAndPrunes(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "page.md"), []byte("page\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "nested", "other.txt"), []byte("skip\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(root, "pages", "stale.md")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	preserved := filepath.Join(root, "pages", "README.txt")
	if err := os.WriteFile(preserved, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecars, err := SyncSidecarTree(ctx, SidecarTreeOptions{
		SourceDir: source,
		RootDir:   root,
		TargetDir: "pages",
		Kind:      "markdown",
		Include:   func(rel string) bool { return strings.HasSuffix(rel, ".md") },
		Prune:     func(rel string) bool { return strings.HasSuffix(rel, ".md") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sidecars) != 1 || sidecars[0].Path != "pages/page.md" || sidecars[0].Size != 5 || len(sidecars[0].SHA256) != 64 {
		t.Fatalf("sidecars = %+v", sidecars)
	}
	if _, err := os.Stat(filepath.Join(root, "pages", "page.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale sidecar should be pruned: %v", err)
	}
	if _, err := os.Stat(preserved); err != nil {
		t.Fatalf("excluded sidecar should be preserved: %v", err)
	}
	if _, err := SyncSidecarTree(ctx, SidecarTreeOptions{SourceDir: source, RootDir: root, TargetDir: "../escape"}); err == nil {
		t.Fatal("escaping sidecar target should fail")
	}
	if _, err := SyncSidecarTree(ctx, SidecarTreeOptions{SourceDir: source, RootDir: source, TargetDir: "pages"}); err == nil {
		t.Fatal("overlapping sidecar trees should fail")
	}
}

func TestImportPlanReportsFirstRemovedTable(t *testing.T) {
	current := Manifest{Version: 1, Tables: []TableManifest{{Name: "kept"}}}
	for _, removed := range [][2]string{{"alpha", "zeta"}, {"zeta", "alpha"}} {
		previous := Manifest{Version: 1, Tables: []TableManifest{{Name: "kept"}, {Name: removed[0]}, {Name: removed[1]}}}
		for _, planImport := range []func(Manifest, Manifest) ImportPlan{PlanIncrementalImport, PlanMergeImport} {
			for range 32 {
				plan := planImport(previous, current)
				if !plan.Full || plan.Reason != "table removed: "+removed[0] {
					t.Fatalf("previous tables %v: got %+v", previous.Tables, plan)
				}
			}
		}
	}
}

func TestPlanIncrementalImportDetectsTailFiles(t *testing.T) {
	previous := Manifest{
		Version: 1,
		Tables: []TableManifest{{
			Name:    "things",
			Columns: []string{"id", "body"},
			Rows:    1,
			Files:   []string{"tables/things/000000.jsonl.gz"},
			FileManifests: []FileManifest{{
				Path:   "tables/things/000000.jsonl.gz",
				Rows:   1,
				Size:   100,
				SHA256: "same",
			}},
		}},
	}
	current := Manifest{
		Version: 1,
		Tables: []TableManifest{{
			Name:    "things",
			Columns: []string{"id", "body"},
			Rows:    2,
			Files:   []string{"tables/things/000000.jsonl.gz", "tables/things/000001.jsonl.gz"},
			FileManifests: []FileManifest{{
				Path:   "tables/things/000000.jsonl.gz",
				Rows:   1,
				Size:   100,
				SHA256: "same",
			}, {
				Path:   "tables/things/000001.jsonl.gz",
				Rows:   1,
				Size:   20,
				SHA256: "new",
			}},
		}},
	}
	plan := PlanIncrementalImport(previous, current)
	if plan.Full || len(plan.Tables) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	table := plan.Tables[0]
	if table.Mode != TableImportFiles || len(table.Files) != 1 || table.Files[0].SHA256 != "new" {
		t.Fatalf("table plan = %+v", table)
	}
}

func TestPlanIncrementalImportReplacesUnsafeTailChanges(t *testing.T) {
	previous := Manifest{
		Version: 1,
		Tables: []TableManifest{{
			Name:    "things",
			Columns: []string{"id", "body"},
			Rows:    2,
			Files:   []string{"tables/things/000000.jsonl.gz"},
			FileManifests: []FileManifest{{
				Path:   "tables/things/000000.jsonl.gz",
				Rows:   2,
				Size:   100,
				SHA256: "old",
			}},
		}},
	}
	current := Manifest{
		Version: 1,
		Tables: []TableManifest{{
			Name:    "things",
			Columns: []string{"id", "body"},
			Rows:    2,
			Files:   []string{"tables/things/000000.jsonl.gz"},
			FileManifests: []FileManifest{{
				Path:   "tables/things/000000.jsonl.gz",
				Rows:   2,
				Size:   100,
				SHA256: "new",
			}},
		}},
	}
	plan := PlanIncrementalImport(previous, current)
	if plan.Full || len(plan.Tables) != 1 || plan.Tables[0].Mode != TableImportReplace {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestPlanMergeImportUsesChangedFilesWithoutReplacement(t *testing.T) {
	previous := Manifest{
		Version: 1,
		Tables: []TableManifest{{
			Name:    "things",
			Columns: []string{"id", "body"},
			Files:   []string{"tables/things/000000.jsonl.gz", "tables/things/000001.jsonl.gz"},
			FileManifests: []FileManifest{
				{Path: "tables/things/000000.jsonl.gz", Rows: 2, Size: 100, SHA256: "same"},
				{Path: "tables/things/000001.jsonl.gz", Rows: 1, Size: 50, SHA256: "old"},
			},
		}},
	}
	current := previous
	current.Tables = append([]TableManifest(nil), previous.Tables...)
	current.Tables[0].Files = append([]string(nil), previous.Tables[0].Files...)
	current.Tables[0].FileManifests = []FileManifest{
		{Path: "tables/things/000000.jsonl.gz", Rows: 2, Size: 100, SHA256: "same"},
		{Path: "tables/things/000001.jsonl.gz", Rows: 2, Size: 75, SHA256: "new"},
		{Path: "tables/things/000002.jsonl.gz", Rows: 1, Size: 25, SHA256: "added"},
	}
	current.Tables[0].Files = append(current.Tables[0].Files, "tables/things/000002.jsonl.gz")

	plan := PlanMergeImport(previous, current)
	if plan.Impact() != ImportImpactMerge {
		t.Fatalf("impact = %q, plan = %+v", plan.Impact(), plan)
	}
	if len(plan.Tables) != 1 || plan.Tables[0].Mode != TableImportFiles {
		t.Fatalf("plan = %+v", plan)
	}
	files := plan.Tables[0].Files
	if len(files) != 2 || files[0].SHA256 != "new" || files[1].SHA256 != "added" {
		t.Fatalf("files = %+v", files)
	}
}

func TestPlanMergeImportStillRequiresReplacementForRemovedFiles(t *testing.T) {
	previous := Manifest{Version: 1, Tables: []TableManifest{{
		Name: "things", Columns: []string{"id"}, Files: []string{"one", "two"},
		FileManifests: []FileManifest{{Path: "one", SHA256: "one"}, {Path: "two", SHA256: "two"}},
	}}}
	current := Manifest{Version: 1, Tables: []TableManifest{{
		Name: "things", Columns: []string{"id"}, Files: []string{"one"},
		FileManifests: []FileManifest{{Path: "one", SHA256: "one"}},
	}}}

	plan := PlanMergeImport(previous, current)
	if plan.Impact() != ImportImpactReplace || plan.Tables[0].Reason != "files removed" {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestImportPlansCompareColumnNames(t *testing.T) {
	columns := []string{"id", "body", "updated_at"}
	reordered := []string{"id", "updated_at", "body"}
	files := []FileManifest{{Path: "one", SHA256: "one"}, {Path: "two", SHA256: "two"}}
	for _, tc := range []struct {
		name            string
		previousColumns []string
		currentColumns  []string
		previousFiles   []FileManifest
		currentFiles    []FileManifest
		mode            TableImportMode
		reason          string
	}{
		{name: "reordered unchanged shards", previousColumns: columns, currentColumns: reordered, mode: TableImportSkip, reason: "unchanged"},
		{name: "reordered changed shard", previousColumns: columns, currentColumns: reordered, currentFiles: []FileManifest{{Path: "one", SHA256: "edited"}, files[1]}, mode: TableImportFiles, reason: "merge changed files"},
		{name: "added column", previousColumns: columns, currentColumns: append(slices.Clone(columns), "extra"), mode: TableImportReplace, reason: "columns changed"},
		{name: "removed column", previousColumns: columns, currentColumns: []string{"id", "body"}, mode: TableImportReplace, reason: "columns changed"},
		{name: "renamed column", previousColumns: columns, currentColumns: []string{"id", "body", "revision"}, mode: TableImportReplace, reason: "columns changed"},
		{name: "duplicate previous column", previousColumns: []string{"id", "body", "body"}, currentColumns: columns, mode: TableImportReplace, reason: "columns changed"},
		{name: "duplicate current column", previousColumns: columns, currentColumns: []string{"id", "body", "body"}, mode: TableImportReplace, reason: "columns changed"},
		{name: "same duplicate columns", previousColumns: []string{"id", "body", "body"}, currentColumns: []string{"id", "body", "body"}, mode: TableImportReplace, reason: "columns changed"},
		{name: "reordered removed shard", previousColumns: columns, currentColumns: reordered, currentFiles: files[:1], mode: TableImportReplace, reason: "files removed"},
		{name: "reordered missing previous fingerprint", previousColumns: columns, currentColumns: reordered, previousFiles: []FileManifest{{Path: "one"}, files[1]}, mode: TableImportReplace, reason: "missing file fingerprints"},
		{name: "reordered missing current fingerprint", previousColumns: columns, currentColumns: reordered, currentFiles: []FileManifest{{Path: "one"}, files[1]}, mode: TableImportReplace, reason: "missing file fingerprints"},
	} {
		for _, merge := range []bool{false, true} {
			name := "incremental/"
			if merge {
				name = "merge/"
			}
			t.Run(name+tc.name, func(t *testing.T) {
				previousFiles, currentFiles := tc.previousFiles, tc.currentFiles
				if previousFiles == nil {
					previousFiles = files
				}
				if currentFiles == nil {
					currentFiles = files
				}
				previous := Manifest{Version: 1, Tables: []TableManifest{{Name: "things", Columns: slices.Clone(tc.previousColumns), FileManifests: previousFiles}}}
				current := Manifest{Version: 1, Tables: []TableManifest{{Name: "things", Columns: slices.Clone(tc.currentColumns), FileManifests: currentFiles}}}
				mode, reason := tc.mode, tc.reason
				var plan ImportPlan
				if merge {
					plan = PlanMergeImport(previous, current)
				} else {
					plan = PlanIncrementalImport(previous, current)
					if mode == TableImportFiles {
						mode, reason = TableImportReplace, "non-tail file changed"
					}
				}
				if plan.Full || len(plan.Tables) != 1 || plan.Tables[0].Mode != mode || plan.Tables[0].Reason != reason {
					t.Fatalf("want %s (%s), got %+v", mode, reason, plan)
				}
				if mode == TableImportFiles && (len(plan.Tables[0].Files) != 1 || plan.Tables[0].Files[0].SHA256 != "edited") {
					t.Fatalf("unchanged shard selected: %+v", plan.Tables[0].Files)
				}
				if !slices.Equal(previous.Tables[0].Columns, tc.previousColumns) || !slices.Equal(current.Tables[0].Columns, tc.currentColumns) || !slices.Equal(plan.Tables[0].Table.Columns, tc.currentColumns) {
					t.Fatal("planner changed manifest column order")
				}
			})
		}
	}
}

func TestPlanMergeImportMergesNewTables(t *testing.T) {
	current := Manifest{Version: 1, Tables: []TableManifest{{
		Name: "things", Columns: []string{"id"}, Files: []string{"one"},
		FileManifests: []FileManifest{{Path: "one", SHA256: "one"}},
	}}}

	plan := PlanMergeImport(Manifest{Version: 1}, current)
	if plan.Impact() != ImportImpactMerge || plan.Tables[0].Mode != TableImportFiles {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestImportPlanImpact(t *testing.T) {
	if impact := (ImportPlan{}).Impact(); impact != ImportImpactNone {
		t.Fatalf("empty impact = %q", impact)
	}
	if impact := (ImportPlan{Tables: []TableImportPlan{{Mode: TableImportFiles}}}).Impact(); impact != ImportImpactMerge {
		t.Fatalf("merge impact = %q", impact)
	}
	if impact := (ImportPlan{Full: true}).Impact(); impact != ImportImpactReplace {
		t.Fatalf("full impact = %q", impact)
	}
}

func TestImportIncrementalImportsOnlyPlannedFiles(t *testing.T) {
	ctx := context.Background()
	src := openThingsStore(t, ctx, "src.db")
	defer src.Close()
	mustExec(t, src.DB(), `insert into things(id, body) values('one', 'same')`)
	root := t.TempDir()
	previous, err := Export(ctx, ExportOptions{
		DB:            src.DB(),
		RootDir:       root,
		Tables:        []string{"things"},
		MaxShardBytes: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	dst := openThingsStore(t, ctx, "dst.db")
	defer dst.Close()
	if _, err := Import(ctx, ImportOptions{DB: dst.DB(), RootDir: root}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, dst.DB(), `insert into things(id, body) values('local', 'keep')`)

	mustExec(t, src.DB(), `insert into things(id, body) values('two', 'added')`)
	current, err := Export(ctx, ExportOptions{
		DB:            src.DB(),
		RootDir:       root,
		Tables:        []string{"things"},
		MaxShardBytes: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, plan, err := ImportIncremental(ctx, IncrementalImportOptions{
		DB:       dst.DB(),
		RootDir:  root,
		Previous: previous,
		Current:  current,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Tables) != 1 || plan.Tables[0].Mode != TableImportFiles {
		t.Fatalf("plan = %+v", plan)
	}
	var got string
	if err := dst.DB().QueryRowContext(ctx, `select group_concat(id || ':' || body, ',') from (select id, body from things order by id)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "local:keep,one:same,two:added" {
		t.Fatalf("things = %q", got)
	}
}

func TestImportIncrementalReplacesChangedTailShard(t *testing.T) {
	ctx := context.Background()
	src := openThingsStore(t, ctx, "src.db")
	defer src.Close()
	mustExec(t, src.DB(), `insert into things(id, body) values('one', 'same')`)
	mustExec(t, src.DB(), `insert into things(id, body) values('two', 'old')`)
	root := t.TempDir()
	previous, err := Export(ctx, ExportOptions{DB: src.DB(), RootDir: root, Tables: []string{"things"}})
	if err != nil {
		t.Fatal(err)
	}

	dst := openThingsStore(t, ctx, "dst.db")
	defer dst.Close()
	if _, err := Import(ctx, ImportOptions{DB: dst.DB(), RootDir: root}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, src.DB(), `delete from things where id = 'two'`)
	mustExec(t, src.DB(), `insert into things(id, body) values('three', 'added')`)
	current, err := Export(ctx, ExportOptions{DB: src.DB(), RootDir: root, Tables: []string{"things"}})
	if err != nil {
		t.Fatal(err)
	}
	_, plan, err := ImportIncremental(ctx, IncrementalImportOptions{
		DB:       dst.DB(),
		RootDir:  root,
		Previous: previous,
		Current:  current,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Tables) != 1 || plan.Tables[0].Mode != TableImportReplace {
		t.Fatalf("plan = %+v", plan)
	}
	var got string
	if err := dst.DB().QueryRowContext(ctx, `select group_concat(id || ':' || body, ',') from (select id, body from things order by id)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "one:same,three:added" {
		t.Fatalf("things = %q", got)
	}
}

func TestImportIncrementalMergeMapsReorderedColumnsAndPreservesLocalRows(t *testing.T) {
	ctx := context.Background()
	src := openThingsStore(t, ctx, "src.db")
	defer src.Close()
	mustExec(t, src.DB(), `insert into things(id, body) values('one', 'old')`)
	root := t.TempDir()
	previous, err := Export(ctx, ExportOptions{DB: src.DB(), RootDir: root, Tables: []string{"things"}})
	if err != nil {
		t.Fatal(err)
	}

	dst := openThingsStore(t, ctx, "dst.db")
	defer dst.Close()
	if _, err := Import(ctx, ImportOptions{DB: dst.DB(), RootDir: root}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, dst.DB(), `insert into things(id, body) values('local', 'keep')`)
	mustExec(t, src.DB(), `alter table things rename to previous_things;
create table things(body text not null, id text primary key);
insert into things(id, body) select id, body from previous_things;
drop table previous_things;`)
	mustExec(t, src.DB(), `update things set body = 'new' where id = 'one'`)
	mustExec(t, src.DB(), `insert into things(id, body) values('two', 'added')`)
	current, err := Export(ctx, ExportOptions{DB: src.DB(), RootDir: root, Tables: []string{"things"}})
	if err != nil {
		t.Fatal(err)
	}
	plan := PlanMergeImport(previous, current)
	if plan.Impact() != ImportImpactMerge {
		t.Fatalf("plan = %+v", plan)
	}
	if _, _, err := ImportIncremental(ctx, IncrementalImportOptions{
		DB:      dst.DB(),
		RootDir: root,
		Current: current,
		Plan:    plan,
	}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := dst.DB().QueryRowContext(ctx, `select group_concat(id || ':' || body, ',') from (select id, body from things order by id)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "local:keep,one:new,two:added" {
		t.Fatalf("things = %q", got)
	}
}

func TestMergeImportReplacesRowsWithConflictingUniqueValues(t *testing.T) {
	ctx := t.Context()
	source := openThingsStore(t, ctx, "source.db")
	defer source.Close()
	root := t.TempDir()
	mustExec(t, source.DB(), "insert into things values ('base', 'original')")
	options := ExportOptions{DB: source.DB(), RootDir: root, Tables: []string{"things"}}
	previous, err := Export(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, source.DB(), "insert into things values ('incoming', 'shared')")
	current, err := Export(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	plan := PlanMergeImport(previous, current)
	if plan.Impact() != ImportImpactMerge {
		t.Fatalf("expected a merge, got %+v", plan)
	}

	target := openThingsStore(t, ctx, "target.db")
	defer target.Close()
	mustExec(t, target.DB(), "create unique index things_body on things(body)")
	mustExec(t, target.DB(), "insert into things values ('base', 'original'), ('local', 'shared'), ('unrelated', 'keep')")
	if _, _, err := ImportIncremental(ctx, IncrementalImportOptions{
		DB: target.DB(), RootDir: root, Current: current, Plan: plan,
	}); err != nil {
		t.Fatal(err)
	}
	var rows string
	err = target.DB().QueryRowContext(ctx, `select group_concat(id || ':' || body, ',')
from (select id, body from things order by id)`).Scan(&rows)
	if err != nil {
		t.Fatal(err)
	}
	if rows != "base:original,incoming:shared,unrelated:keep" {
		t.Fatalf("rows after merge = %q", rows)
	}
}

func TestImportPreservesEmptyDeleteTablesBackingArray(t *testing.T) {
	ctx := t.Context()
	st := openThingsStore(t, ctx, "archive.db")
	defer st.Close()
	root := t.TempDir()
	if _, err := Export(ctx, ExportOptions{DB: st.DB(), RootDir: root, Tables: []string{"things"}}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, st.DB(), "insert into things values ('local', 'data')")

	tables := []string{"retained"}
	if _, err := Import(ctx, ImportOptions{DB: st.DB(), RootDir: root, DeleteTables: tables[:0]}); err != nil {
		t.Fatal(err)
	}
	if tables[0] != "retained" {
		t.Fatalf("Import overwrote the caller's table name with %q", tables[0])
	}
	var rows int
	if err := st.DB().QueryRowContext(ctx, "select count(*) from things").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("default import left %d rows, %v", rows, err)
	}
}

func TestImportHooks(t *testing.T) {
	ctx := context.Background()
	src, err := store.Open(ctx, store.Options{
		Path:   filepath.Join(t.TempDir(), "src.db"),
		Schema: `create table things(id text primary key, keep integer not null);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	mustExec(t, src.DB(), `insert into things(id, keep) values('new', 1)`)
	root := t.TempDir()
	if _, err := Export(ctx, ExportOptions{DB: src.DB(), RootDir: root, Tables: []string{"things"}}); err != nil {
		t.Fatal(err)
	}

	dst, err := store.Open(ctx, store.Options{
		Path:   filepath.Join(t.TempDir(), "dst.db"),
		Schema: `create table things(id text primary key, keep integer not null); create table audit(event text not null);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	mustExec(t, dst.DB(), `insert into things(id, keep) values('local', 0)`)
	if _, err := Import(ctx, ImportOptions{
		DB:      dst.DB(),
		RootDir: root,
		BeforeImport: func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `insert into audit(event) values('before')`)
			return err
		},
		DeleteTable: func(ctx context.Context, tx *sql.Tx, table string) error {
			_, err := tx.ExecContext(ctx, `delete from `+store.QuoteIdent(table)+` where keep != 0`)
			return err
		},
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := dst.DB().QueryRowContext(ctx, `select count(*) from things where id = 'local'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("custom delete hook removed local row")
	}
}

func TestImportReportsTableAndFileProgress(t *testing.T) {
	ctx := context.Background()
	src := openThingsStore(t, ctx, "src.db")
	defer src.Close()
	mustExec(t, src.DB(), `insert into things(id, body) values('one', 'keep')`)
	mustExec(t, src.DB(), `insert into things(id, body) values('two', 'skip')`)
	root := t.TempDir()
	if _, err := Export(ctx, ExportOptions{DB: src.DB(), RootDir: root, Tables: []string{"things"}}); err != nil {
		t.Fatal(err)
	}

	dst := openThingsStore(t, ctx, "dst.db")
	defer dst.Close()
	var progress []ImportProgress
	if _, err := Import(ctx, ImportOptions{
		DB:      dst.DB(),
		RootDir: root,
		Filter: func(table string, row map[string]any) (bool, error) {
			return row["id"] != "two", nil
		},
		Progress: func(event ImportProgress) {
			progress = append(progress, event)
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"table_start", "file_start", "file_done", "table_done"} {
		if !containsImportPhase(progress, phase) {
			t.Fatalf("progress missing %q: %+v", phase, progress)
		}
	}
	if got := progress[len(progress)-1]; got.Phase != "table_done" || got.Table != "things" || got.Rows != 1 || got.TotalRows != 2 {
		t.Fatalf("table_done progress = %+v", got)
	}
}

func TestImportFilterSkipsRows(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	rel := filepath.ToSlash(filepath.Join("tables", "messages", "000000.jsonl.gz"))
	writeGzipJSONL(t,
		filepath.Join(root, filepath.FromSlash(rel)),
		map[string]any{"id": "public", "guild_id": "g1", "body": "keep"},
		map[string]any{"id": "dm", "guild_id": "@me", "body": "skip"},
	)
	if err := WriteManifest(root, Manifest{
		Version:     1,
		GeneratedAt: time.Date(2026, 5, 2, 9, 5, 0, 0, time.UTC),
		Tables: []TableManifest{{
			Name:    "messages",
			Files:   []string{rel},
			Columns: []string{"id", "guild_id", "body"},
			Rows:    2,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	dst, err := store.Open(ctx, store.Options{
		Path:   filepath.Join(t.TempDir(), "dst.db"),
		Schema: `create table messages(id text primary key, guild_id text not null, body text not null);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if _, err := Import(ctx, ImportOptions{
		DB:      dst.DB(),
		RootDir: root,
		Filter: func(table string, row map[string]any) (bool, error) {
			return !(table == "messages" && row["guild_id"] == "@me"), nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := dst.DB().QueryRowContext(ctx, `select group_concat(id || ':' || guild_id || ':' || body, ',') from (select * from messages order by id)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "public:g1:keep" {
		t.Fatalf("imported messages = %q", got)
	}
}

func containsImportPhase(progress []ImportProgress, phase string) bool {
	for _, event := range progress {
		if event.Phase == phase {
			return true
		}
	}
	return false
}

func openThingsStore(t *testing.T, ctx context.Context, name string) *store.Store {
	t.Helper()
	db, err := store.Open(ctx, store.Options{
		Path:   filepath.Join(t.TempDir(), name),
		Schema: `create table things(id text primary key, body text not null);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func mustExec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func writeGzipJSONL(t *testing.T, path string, rows ...map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	enc := json.NewEncoder(gz)
	for _, row := range rows {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
