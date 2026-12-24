package backup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openclaw/crawlkit/mirror"
)

type row struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

func TestWriteReadEncryptedSnapshot(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	recipientFromIdentity, err := RecipientFromIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	if recipientFromIdentity != recipient {
		t.Fatalf("recipient from identity = %q, want %q", recipientFromIdentity, recipient)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	if err := os.MkdirAll(cfg.Repo, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest, err := WriteSnapshot(context.Background(), cfg, []Shard{
		{Table: "messages", Path: "data/messages/2026/05.jsonl.gz.age", Rows: []row{{ID: "1", Body: "hello"}}},
	}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Counts["messages"] != 1 || len(manifest.Shards) != 1 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	stored, err := ReadManifest(cfg.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Counts["messages"] != 1 || len(stored.Shards) != 1 {
		t.Fatalf("unexpected stored manifest: %+v", stored)
	}
	decoded, err := ReadSnapshot(cfg, manifest)
	if err != nil {
		t.Fatal(err)
	}
	var rows []row
	if err := DecodeJSONL(decoded[0].Plaintext, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Body != "hello" {
		t.Fatalf("unexpected rows: %+v", rows)
	}
}

func TestWriteSnapshotHonorsCanceledContext(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = WriteSnapshot(ctx, cfg, []Shard{
		{Table: "messages", Path: "data/messages/2026/05.jsonl.gz.age", Rows: []row{{ID: "1", Body: "hello"}}},
	}, Manifest{})
	if err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(filepath.Join(cfg.Repo, "manifest.json")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest stat err = %v", statErr)
	}
}

func TestWriteSnapshotSupportsStableCountKeys(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	manifest, err := WriteSnapshot(context.Background(), cfg, []Shard{
		{Table: "group_participants", CountKey: "participants", Path: "data/participants.jsonl.gz.age", Rows: []row{{ID: "1"}}},
	}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Counts["participants"] != 1 {
		t.Fatalf("stable count key missing: %+v", manifest.Counts)
	}
	if _, ok := manifest.Counts["group_participants"]; ok {
		t.Fatalf("table name leaked into counts: %+v", manifest.Counts)
	}
}

func TestWriteShardVersionsChangedExistingManifestPath(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	rel := "data/messages/2026/05.jsonl.gz.age"
	oldPath, err := ResolveShardPath(cfg.Repo, rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte("old encrypted shard"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := Manifest{Shards: []ShardEntry{{Table: "messages", Path: rel, SHA256: "old-hash"}}}
	entry, err := WriteShard(cfg, old, "messages", rel, []byte("new plaintext\n"), 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Path == rel {
		t.Fatalf("changed shard reused old path %q", rel)
	}
	data, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "old encrypted shard" {
		t.Fatalf("old shard was overwritten: %q", data)
	}
	if _, err := os.Stat(filepath.Join(cfg.Repo, filepath.FromSlash(entry.Path))); err != nil {
		t.Fatalf("new shard missing: %v", err)
	}

	sameHashOld := Manifest{Shards: []ShardEntry{{Table: "messages", Path: rel, SHA256: SHA256Hex([]byte("new plaintext\n"))}}}
	entry, err = WriteShard(cfg, sameHashOld, "messages", rel, []byte("new plaintext\n"), 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Path == rel {
		t.Fatalf("re-encrypted shard reused old path %q", rel)
	}
	rotated := entry
	entry, err = WriteShard(cfg, Manifest{Shards: []ShardEntry{rotated}}, "messages", rel, []byte("new plaintext\n"), 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if entry != rotated {
		t.Fatalf("unchanged versioned shard was rewritten: got %+v, want %+v", entry, rotated)
	}
}

func TestPublicBackupHelpers(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	plaintext, rows, err := EncodeJSONL([]row{{ID: "1", Body: "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	if rows != 1 || len(plaintext) == 0 {
		t.Fatalf("encoded rows=%d bytes=%d", rows, len(plaintext))
	}
	ciphertext, hash, err := EncryptShard(plaintext, cfg.Recipients)
	if err != nil {
		t.Fatal(err)
	}
	if hash != SHA256Hex(plaintext) || len(ciphertext) == 0 {
		t.Fatalf("hash=%q ciphertext=%d", hash, len(ciphertext))
	}
	entry, err := WriteShard(cfg, Manifest{}, "messages", "data/messages/2026/05.jsonl.gz.age", plaintext, rows, false)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Path == "" || entry.SHA256 != hash {
		t.Fatalf("entry = %+v", entry)
	}
	if err := WriteManifest(cfg.Repo, Manifest{Format: FormatVersion, Encrypted: true, Shards: []ShardEntry{entry}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(cfg.Repo); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(cfg.Repo, "data", "messages", "stale.age")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	keptPath := filepath.Join(cfg.Repo, filepath.FromSlash(entry.Path))
	before, err := os.ReadFile(keptPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards(cfg.Repo, []ShardEntry{entry}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale shard stat err = %v", err)
	}
	if after, err := os.ReadFile(keptPath); err != nil || string(after) != string(before) {
		t.Fatalf("cleanup changed kept shard: %v", err)
	}
}

func TestResolveShardPathRejectsEscapes(t *testing.T) {
	for _, rel := range []string{"../x.age", "data/../x.age", "data/x.txt", "/data/x.age", `data\files\index.jsonl.gz.age`, `data/files\index.jsonl.gz.age`} {
		if _, err := ResolveShardPath(t.TempDir(), rel); err == nil {
			t.Fatalf("expected error for %q", rel)
		}
	}
}

func TestHistoryReturnsNoEntriesOnReadFailure(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(empty, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_TEMPLATE_DIR", empty)
	t.Setenv("GIT_ALLOW_PROTOCOL", "")
	ctx := t.Context()
	opts := mirror.Options{RepoPath: t.TempDir()}
	entries, err := History(ctx, opts, 1)
	if err != nil || entries == nil || len(entries) != 0 {
		t.Fatalf("empty repository history = %#v, %v", entries, err)
	}

	for _, body := range []string{"{", `{"format":1,"counts":{"messages":7}}`} {
		if err := os.WriteFile(filepath.Join(opts.RepoPath, "manifest.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if committed, err := mirror.Commit(ctx, opts, "update manifest"); err != nil || !committed {
			t.Fatalf("commit manifest = %v, %v", committed, err)
		}
	}
	entries, err = History(ctx, opts, 1)
	if err != nil || len(entries) != 1 || entries[0].Manifest.Counts["messages"] != 7 {
		t.Fatalf("latest history = %#v, %v", entries, err)
	}
	entries, err = History(ctx, opts, 2)
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) || entries != nil {
		t.Fatalf("history containing invalid older manifest = %#v, %v", entries, err)
	}

	if err := mirror.EnsureRepo(ctx, mirror.Options{RepoPath: opts.RepoPath, Remote: opts.RepoPath}); err != nil {
		t.Fatal(err)
	}
	entries, err = History(ctx, opts, 1)
	if err == nil || entries != nil {
		t.Fatalf("history after a blocked origin fetch = %#v, %v", entries, err)
	}
}

func TestHistoricalEncryptedSnapshot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	mirrorOpts := mirror.Options{RepoPath: cfg.Repo, Branch: "main"}
	if err := mirror.EnsureRepo(ctx, mirrorOpts); err != nil {
		t.Fatal(err)
	}
	mediaSource := filepath.Join(dir, "media.txt")
	if err := os.WriteFile(mediaSource, []byte("first media"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstManifest, err := WriteSnapshotWithFiles(ctx, cfg, []Shard{
		{Table: "messages", Path: "data/messages.jsonl.gz.age", Rows: []row{{ID: "1", Body: "first"}}},
	}, []File{{Path: "media/file.txt", Source: mediaSource}}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := mirror.Commit(ctx, mirrorOpts, "snapshot one"); err != nil || !committed {
		t.Fatalf("first commit = %v, %v", committed, err)
	}
	first, err := mirror.ResolveCommit(ctx, mirrorOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.CreateImmutableTag(ctx, mirrorOpts, "snapshot/one"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mediaSource, []byte("second media"), 0o600); err != nil {
		t.Fatal(err)
	}
	secondManifest, err := WriteSnapshotWithFiles(ctx, cfg, []Shard{
		{Table: "messages", Path: "data/messages.jsonl.gz.age", Rows: []row{{ID: "1", Body: "second"}}},
	}, []File{{Path: "media/file.txt", Source: mediaSource}}, firstManifest)
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := mirror.Commit(ctx, mirrorOpts, "snapshot two"); err != nil || !committed {
		t.Fatalf("second commit = %v, %v", committed, err)
	}
	second, err := mirror.ResolveCommit(ctx, mirrorOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	history, err := History(ctx, mirrorOpts, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Ref != second || history[1].Ref != first || len(history[1].Tags) != 1 {
		t.Fatalf("history = %#v", history)
	}
	manifest, ref, err := ReadManifestAt(ctx, mirrorOpts, "snapshot/one")
	if err != nil {
		t.Fatal(err)
	}
	if ref != first || manifest.Counts["messages"] != 1 {
		t.Fatalf("manifest at ref = %#v, %s", manifest, ref)
	}
	decoded, resolved, err := ReadSnapshotAt(ctx, cfg, mirrorOpts, manifest, "snapshot/one")
	if err != nil {
		t.Fatal(err)
	}
	if resolved != first || len(decoded) != 1 {
		t.Fatalf("decoded historical snapshot = %#v at %s", decoded, resolved)
	}
	var historicalRows []row
	if err := DecodeJSONL(decoded[0].Plaintext, &historicalRows); err != nil {
		t.Fatal(err)
	}
	if len(historicalRows) != 1 || historicalRows[0].Body != "first" {
		t.Fatalf("historical rows = %#v", historicalRows)
	}
	t.Run("empty record manifest", func(t *testing.T) {
		empty := manifest
		empty.Shards = nil
		got, commit, err := ReadSnapshotAt(ctx, cfg, mirrorOpts, empty, "snapshot/one")
		if err != nil || got != nil || commit != first {
			t.Fatalf("empty manifest returned %d records (nil=%v), commit %q, err %v; want commit %q", len(got), got == nil, commit, err, first)
		}
	})
	t.Run("late record failure", func(t *testing.T) {
		withMissing := manifest
		missing := decoded[0].Entry
		missing.Path = "data/missing.jsonl.gz.age"
		withMissing.Shards = append(slices.Clone(manifest.Shards), missing)
		got, commit, err := ReadSnapshotAt(ctx, cfg, mirrorOpts, withMissing, "snapshot/one")
		if err == nil || got != nil || commit != "" {
			t.Fatalf("missing final shard returned %d records (nil=%v), commit %q, err %v", len(got), got == nil, commit, err)
		}
	})
	restoreRoot := filepath.Join(dir, "historical-restore")
	if err := os.MkdirAll(restoreRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	restored, restoredRef, err := RestoreFilesAt(ctx, cfg, mirrorOpts, manifest, "snapshot/one", restoreRoot)
	if err != nil {
		t.Fatal(err)
	}
	if restored != 1 || restoredRef != first {
		t.Fatalf("historical files = %d at %s", restored, restoredRef)
	}
	mediaBody, err := os.ReadFile(filepath.Join(restoreRoot, "media", "file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(mediaBody) != "first media" {
		t.Fatalf("historical media = %q", mediaBody)
	}
	if secondManifest.Counts["messages"] != 1 {
		t.Fatalf("second manifest = %#v", secondManifest)
	}
}

func TestEncodeJSONLDiscardsPrefixOnRowError(t *testing.T) {
	data, count, err := EncodeJSONL([]any{17, make(chan int)})
	var unsupported *json.UnsupportedTypeError
	if !errors.As(err, &unsupported) {
		t.Fatalf("encode error = %v, want an unsupported row type", err)
	}
	if data != nil || count != 0 {
		t.Fatalf("failed encoding returned %q and %d rows", data, count)
	}
}

func TestDecodeJSONLKeepsAcceptedRowsOnSyntaxError(t *testing.T) {
	rows := []int{11}
	err := DecodeJSONL([]byte("17\r\nNaN\n23\n"), &rows)
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		t.Fatalf("decode error = %v, want a syntax error", err)
	}
	if want := []int{11, 17}; !slices.Equal(rows, want) {
		t.Fatalf("decoded rows = %v, want %v", rows, want)
	}
}

func TestEncodeJSONLCountsTrailingNewlineInRowLimit(t *testing.T) {
	const limit = 16 * 1024 * 1024
	value := strings.Repeat("x", limit-len(`""`))
	data, count, err := EncodeJSONL([]string{"ok", value})
	if err == nil || data != nil || count != 0 {
		t.Fatalf("one byte over the row limit: bytes = %d, count = %d, error = %v", len(data), count, err)
	}
}

func TestJSONLRowLimitAllowsMultipleBoundaryRows(t *testing.T) {
	const limit = 16 * 1024 * 1024
	const emptyStringRow = "\"\"\n"
	value := strings.Repeat("x", limit-len(emptyStringRow))
	plaintext, count, err := EncodeJSONL([]string{value, value})
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || len(plaintext) != 2*limit {
		t.Fatalf("encoded rows = %d, bytes = %d", count, len(plaintext))
	}
	var decoded []string
	if err := DecodeJSONL(plaintext, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 2 || decoded[0] != value || decoded[1] != value {
		t.Fatal("boundary rows did not round-trip")
	}
}

func TestBackupArchiveUsesSelectedDirectory(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX directory selection")
	}
	base := t.TempDir()
	child := filepath.Join(base, "physical", "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	selected := filepath.Join(base, "physical", "archive")
	spelling := link + "/../archive"
	neighbor := filepath.Join(base, "archive")
	old := Manifest{Format: 1, Counts: map[string]int{"neighbor": 7}}
	if err := WriteManifest(neighbor, old); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(spelling); !os.IsNotExist(err) {
		t.Fatalf("read before archive creation: %v", err)
	}
	identity := filepath.Join(base, "identity")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: spelling, Identity: identity, Recipients: []string{recipient}}
	prior, err := WriteShard(cfg, Manifest{}, "records", "data/prior.age", []byte("prior"), 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(selected, filepath.FromSlash(prior.Path))); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(selected, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("manifest after writing the first shard: %v", err)
	}
	if err := WriteManifest(spelling, Manifest{Format: 1}); err != nil {
		t.Fatal(err)
	}
	got, err := WriteSnapshot(t.Context(), cfg, []Shard{{Table: "items", Path: "data/items.age", Rows: []string{"one"}}}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	disk, err := ReadManifest(selected)
	if err != nil || !EquivalentManifest(got, disk) {
		t.Fatalf("selected manifest: %+v, %v", disk, err)
	}
	if _, err := os.Stat(filepath.Join(selected, ".crawlkit-backup.lock")); err != nil {
		t.Fatal(err)
	}
	shards, err := ReadSnapshot(cfg, got)
	if err != nil || len(shards) != 1 || string(shards[0].Plaintext) != "\"one\"\n" {
		t.Fatalf("read selected snapshot: %+v, %v", shards, err)
	}
	if err := RemoveStaleShards(spelling, got.Shards); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(selected, filepath.FromSlash(prior.Path))); !os.IsNotExist(err) {
		t.Fatalf("obsolete shard remains: %v", err)
	}
	other, err := ReadManifest(neighbor)
	if err != nil || !EquivalentManifest(old, other) {
		t.Fatalf("neighbor manifest: %+v, %v", other, err)
	}
	if _, err := os.Stat(filepath.Join(neighbor, "data")); !os.IsNotExist(err) {
		t.Fatalf("unexpected neighbor data: %v", err)
	}
}

func TestPruneChecksManifestBeforeRemovingFiles(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(data, "old.age")
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "manifest.json")
	if err := os.WriteFile(manifest, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards(root, nil); err == nil {
		t.Fatal("pruned with an unreadable manifest")
	}
	if body, err := os.ReadFile(stale); err != nil || string(body) != "old" {
		t.Fatalf("stale object changed after refusal: %q, %v", body, err)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards(root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("pruning without a manifest left the stale object: %v", err)
	}
}
