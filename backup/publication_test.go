package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/openclaw/crawlkit/internal/filelock"
)

func publicationConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	return Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
}

func rotatedConfig(t *testing.T, cfg Config) Config {
	t.Helper()
	next := publicationConfig(t)
	next.Repo = cfg.Repo
	return next
}

func publishedFiles(t *testing.T, repo string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(repo, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.HasSuffix(path, ".lock") {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			rel, relErr := filepath.Rel(repo, path)
			if relErr != nil {
				return relErr
			}
			files[rel] = data
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestSnapshotRefreshRepairsCorruptShard(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	shards := []Shard{{Table: "messages", Path: "data/messages.age", Rows: []row{{ID: "1", Body: "keep this"}}}}
	first, err := WriteSnapshot(ctx, cfg, shards, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	path, err := ResolveShardPath(cfg.Repo, first.Shards[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext[len(ciphertext)-1] ^= 1
	if err := os.WriteFile(path, ciphertext, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSnapshot(cfg, first); err == nil {
		t.Fatal("corrupted fixture still decrypts")
	}
	before := publishedFiles(t, cfg.Repo)
	failing := append(append([]Shard(nil), shards...), Shard{Table: "later", Path: "data/later.age", Rows: make(chan int)})
	if _, err := WriteSnapshot(ctx, cfg, failing, first); err == nil {
		t.Fatal("expected later encoding failure")
	}
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Fatal("failed repair changed published files or leaked replacements")
	}
	refreshed, err := WriteSnapshot(ctx, cfg, shards, first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSnapshot(cfg, refreshed); err != nil {
		t.Fatalf("refresh succeeded but retained corrupt ciphertext: %v", err)
	}
}

func TestSnapshotRefreshWithoutIdentityWritesFreshCiphertext(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	shards := []Shard{{Table: "messages", Path: "data/messages.age", Rows: []row{{ID: "1"}}}}
	first, err := WriteSnapshot(ctx, cfg, shards, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	writer := cfg
	writer.Identity = ""
	next, err := WriteSnapshot(ctx, writer, shards, first)
	if err != nil {
		t.Fatal(err)
	}
	if next.Shards[0].Path == first.Shards[0].Path {
		t.Fatal("reused ciphertext without a verification identity")
	}
	if _, err := ReadSnapshot(cfg, next); err != nil {
		t.Fatalf("recipient-only writer did not produce a readable snapshot: %v", err)
	}
}

func TestSnapshotRefreshRepairsWrongFilePayload(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	source := filepath.Join(t.TempDir(), "source.bin")
	want := []byte("correct media payload")
	if err := os.WriteFile(source, want, 0o600); err != nil {
		t.Fatal(err)
	}
	files := []File{{Path: "media/file.bin", Source: source}}
	first, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	path, err := ResolveShardPath(cfg.Repo, first.Files[0].Shard)
	if err != nil {
		t.Fatal(err)
	}
	wrong, _, err := encryptShardContext(ctx, []byte("incorrect media bytes"), cfg.Recipients)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, wrong, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreFiles(ctx, cfg, first, t.TempDir()); err == nil {
		t.Fatal("wrong payload fixture restored without error")
	}
	next, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, first)
	if err != nil {
		t.Fatal(err)
	}
	restored := t.TempDir()
	if _, err := RestoreFiles(ctx, cfg, next, restored); err != nil {
		t.Fatalf("refresh succeeded but reused incorrect file content: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(restored, "media", "file.bin"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("restored content = %q, err = %v", got, err)
	}
}

func TestSnapshotRotationFailurePreservesPublishedCiphertext(t *testing.T) {
	cfg := publicationConfig(t)
	shards := []Shard{{Table: "messages", Path: "data/messages/01.jsonl.gz.age", Rows: []row{{ID: "1", Body: "first"}}}}
	first, err := WriteSnapshot(context.Background(), cfg, shards, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	shards[0].Rows = []row{{ID: "1", Body: "changed"}}
	current, err := WriteSnapshot(context.Background(), cfg, shards, first)
	if err != nil {
		t.Fatal(err)
	}
	before := publishedFiles(t, cfg.Repo)
	next := rotatedConfig(t, cfg)
	failing := append(append([]Shard(nil), shards...), Shard{Table: "later", Path: "data/later.age", Rows: make(chan int)})
	if _, err := WriteSnapshot(context.Background(), next, failing, current); err == nil {
		t.Fatal("expected later encoding failure")
	}
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Error("failed rotation changed published bytes or leaked unpublished objects")
	}
	if _, err := ReadSnapshot(cfg, current); err != nil {
		t.Fatalf("old recipient cannot read current pack after failure: %v", err)
	}
	rotated, err := WriteSnapshot(context.Background(), next, shards, current)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Shards[0].Path == current.Shards[0].Path {
		t.Fatal("successful rotation reused physical ciphertext path")
	}
	if _, err := ReadSnapshot(next, rotated); err != nil {
		t.Fatalf("new recipient cannot read successful rotation: %v", err)
	}
	unchanged, err := WriteSnapshot(context.Background(), next, shards, rotated)
	if err != nil || !EquivalentManifest(rotated, unchanged) || !unchanged.Exported.Equal(rotated.Exported) {
		t.Fatalf("unchanged generation was rewritten: %+v, %v", unchanged, err)
	}
}

func TestSnapshotIndexRotationManifestFailurePreservesPublishedIndex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix directory permissions")
	}
	cfg := publicationConfig(t)
	source := filepath.Join(t.TempDir(), "media.bin")
	if err := os.WriteFile(source, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := []File{{Path: "media/item.bin", Source: source}}
	first, err := WriteSnapshotWithFiles(context.Background(), cfg, nil, files, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	current, err := WriteSnapshotWithFiles(context.Background(), cfg, nil, files, first)
	if err != nil {
		t.Fatal(err)
	}
	before := publishedFiles(t, cfg.Repo)
	if err := os.Chmod(cfg.Repo, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(cfg.Repo, 0o700)
	if _, err := WriteSnapshotWithFiles(context.Background(), rotatedConfig(t, cfg), nil, files, current); err == nil {
		t.Fatal("expected manifest promotion failure")
	}
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Error("failed rotation changed published bytes or leaked unpublished objects")
	}
	if _, err := RestoreFiles(context.Background(), cfg, current, t.TempDir()); err != nil {
		t.Fatalf("old recipient cannot restore prior files: %v", err)
	}
}

func TestSnapshotCleanupOnlyRemovesPriorManifestPaths(t *testing.T) {
	cfg := publicationConfig(t)
	shards := []Shard{{Table: "messages", Path: "data/messages.age", Rows: []row{{ID: "1"}}}}
	first, err := WriteSnapshot(context.Background(), cfg, shards, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	unowned := filepath.Join(cfg.Repo, "data", "unowned.age")
	if err := os.WriteFile(unowned, []byte("unowned"), 0o600); err != nil {
		t.Fatal(err)
	}
	shards[0].Rows = []row{{ID: "2"}}
	if _, err := WriteSnapshot(context.Background(), cfg, shards, first); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(unowned); err != nil || string(data) != "unowned" {
		t.Fatalf("cleanup removed unowned data: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Repo, first.Shards[0].Path)); !os.IsNotExist(err) {
		t.Fatalf("obsolete owned ciphertext was not removed: %v", err)
	}
}

func TestSnapshotCleanupFailureReturnsCommittedManifest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix directory permissions")
	}
	cfg := publicationConfig(t)
	first, err := WriteSnapshot(context.Background(), cfg, []Shard{
		{Table: "old", Path: "data/old/items.age", Rows: []row{{ID: "1"}}},
	}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(cfg.Repo, "data", "old")
	if err := os.Chmod(oldDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(oldDir, 0o700)
	result, err := WriteSnapshot(context.Background(), cfg, []Shard{
		{Table: "new", Path: "data/new/items.age", Rows: []row{{ID: "2"}}},
	}, first)
	if err == nil || !strings.Contains(err.Error(), "committed") || !strings.Contains(err.Error(), "cleanup") {
		t.Fatalf("missing explicit post-commit cleanup outcome: %v", err)
	}
	actual, readErr := ReadManifest(cfg.Repo)
	if readErr != nil || result.Format != FormatVersion || !EquivalentManifest(result, actual) {
		t.Fatalf("missing committed manifest: result=%+v actual=%+v err=%v", result, actual, readErr)
	}
	if _, err := ReadSnapshot(cfg, result); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotWriterHonorsHeldOSLock(t *testing.T) {
	cfg := publicationConfig(t)
	if err := os.MkdirAll(cfg.Repo, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Acquire(filepath.Join(cfg.Repo, ".crawlkit-backup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := WriteSnapshot(context.Background(), cfg, nil, Manifest{}); err == nil {
		t.Fatal("writer ignored held lock with empty metadata")
	}
	if _, err := os.Stat(filepath.Join(cfg.Repo, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("contending writer touched manifest: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSnapshot(context.Background(), cfg, nil, Manifest{}); err != nil {
		t.Fatal(err)
	}
}

func TestLogicalEntryAcceptsLegacyAndGeneratedPaths(t *testing.T) {
	rel := "data/messages/01.jsonl.gz.age"
	hash := SHA256Hex([]byte("fixture"))
	legacy := versionedShardPath(rel, hash)
	generated := strings.TrimSuffix(legacy, ".age") + "-" + strings.Repeat("a", 32) + ".age"
	for _, physical := range []string{rel, legacy, generated} {
		entry := ShardEntry{Table: "messages", Path: physical, SHA256: hash}
		manifest := Manifest{Shards: []ShardEntry{entry}}
		if got := slices.Collect(manifest.logicalEntries("messages", rel, hash)); !slices.Equal(got, []ShardEntry{entry}) {
			t.Fatalf("logical lookup failed for %q", physical)
		}
		if len(slices.Collect(manifest.logicalEntries("messages", "data/messages/02.jsonl.gz.age", hash))) != 0 {
			t.Fatalf("different logical shard matched %q", physical)
		}
	}
	for _, suffix := range []string{strings.Repeat("A", 32), strings.Repeat("g", 32), "a", strings.Repeat("a", 32) + "/other"} {
		manifest := Manifest{Shards: []ShardEntry{{Table: "messages", Path: strings.TrimSuffix(legacy, ".age") + "-" + suffix + ".age", SHA256: hash}}}
		if len(slices.Collect(manifest.logicalEntries("messages", rel, hash))) != 0 {
			t.Fatalf("invalid generated suffix accepted: %q", suffix)
		}
	}
}

func TestWriteNewShardDoesNotClobberExistingPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.age")
	before := []byte("published ciphertext")
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeNewShard(context.Background(), path, []byte("replacement")); err == nil {
		t.Fatal("existing path accepted")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("existing ciphertext changed: %q, %v", after, err)
	}
}

func TestOversizedBackupRowPreservesPublishedSnapshot(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	shards := []Shard{{Table: "messages", Path: "data/messages/01.jsonl.gz.age", Rows: []row{{ID: "1", Body: "original"}}}}
	first, err := WriteSnapshot(ctx, cfg, shards, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	before := publishedFiles(t, cfg.Repo)
	shards[0].Rows = []row{{ID: "1", Body: strings.Repeat("x", 16*1024*1024)}}
	next, err := WriteSnapshot(ctx, cfg, shards, first)
	if err == nil {
		decoded, readErr := ReadSnapshot(cfg, next)
		if readErr != nil {
			t.Fatalf("read oversized snapshot: %v", readErr)
		}
		var rows []row
		decodeErr := DecodeJSONL(decoded[0].Plaintext, &rows)
		t.Fatalf("oversized backup was published; decode error: %v", decodeErr)
	}
	if !strings.Contains(err.Error(), "JSONL row exceeds") {
		t.Fatalf("unexpected write error: %v", err)
	}
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Fatal("oversized backup changed published files or leaked an object")
	}
	decoded, err := ReadSnapshot(cfg, first)
	if err != nil {
		t.Fatal(err)
	}
	var rows []row
	if err := DecodeJSONL(decoded[0].Plaintext, &rows); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rows, []row{{ID: "1", Body: "original"}}) {
		t.Fatalf("previous backup rows = %+v", rows)
	}
}

func TestRefreshRepeatedLogicalShard(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := profileConfig(t, profile)
			shard := Shard{Table: "messages", Path: "data/messages.age", Rows: []string{"first"}}
			other := shard
			other.Rows = []string{"second"}
			input := []Shard{shard, other, shard}
			before, err := WriteSnapshot(t.Context(), cfg, input, Manifest{})
			profileOK(t, err)
			files := publishedFiles(t, cfg.Repo)
			stored, err := ReadManifest(cfg.Repo)
			profileOK(t, err)
			after, err := WriteSnapshot(t.Context(), cfg, []Shard{other, shard, shard}, before)
			profileOK(t, err)
			if !reflect.DeepEqual(stored, after) || !reflect.DeepEqual(files, publishedFiles(t, cfg.Repo)) {
				t.Fatal("refresh changed the manifest or ciphertext for unchanged repeated shards")
			}
			larger, err := WriteSnapshot(t.Context(), cfg, append(input, shard), after)
			profileOK(t, err)
			decoded, err := ReadSnapshot(cfg, larger)
			profileOK(t, err)
			physical := map[string]bool{}
			rows := map[string]int{}
			for _, record := range decoded {
				physical[record.Entry.Path] = true
				rows[string(record.Plaintext)]++
			}
			if len(physical) != 4 || rows["\"first\"\n"] != 3 || rows["\"second\"\n"] != 1 {
				t.Fatalf("refresh lost a shard: %d paths, rows %v", len(physical), rows)
			}
			for _, entry := range before.Shards {
				if !physical[entry.Path] {
					t.Fatal("refresh replaced an unchanged physical shard")
				}
			}
		})
	}
}

func TestRefreshRepeatedShardWithMissingObject(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := profileConfig(t, profile)
			shard := Shard{Table: "messages", Path: "data/messages.age", Rows: []string{"same"}}
			input := []Shard{shard, shard}
			before, err := WriteSnapshot(t.Context(), cfg, input, Manifest{})
			profileOK(t, err)
			profileOK(t, os.Remove(filepath.Join(cfg.Repo, before.Shards[0].Path)))
			after, err := WriteSnapshot(t.Context(), cfg, input, before)
			profileOK(t, err)
			if _, ok := after.Entry(before.Shards[1].Path); !ok {
				t.Fatal("repair replaced the healthy duplicate")
			}
			rows, err := ReadSnapshot(cfg, after)
			profileOK(t, err)
			if len(rows) != 2 || rows[0].Entry.Path == rows[1].Entry.Path {
				t.Fatal("repair did not restore both physical objects")
			}
		})
	}
}

func TestRefreshPrefersSameTableOverLegacyRename(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := profileConfig(t, profile)
			first := Shard{Table: "a", Path: "data/shared.age", Rows: []int{7}}
			second := first
			second.Table = "b"
			input := []Shard{first, second}
			prior, err := WriteSnapshot(t.Context(), cfg, input, Manifest{})
			profileOK(t, err)
			for i, entry := range prior.Shards {
				if entry.Table == second.Table {
					profileOK(t, os.Rename(filepath.Join(cfg.Repo, entry.Path), filepath.Join(cfg.Repo, second.Path)))
					prior.Shards[i].Path = second.Path
				}
			}
			sort.Slice(prior.Shards, func(i, j int) bool { return prior.Shards[i].Path < prior.Shards[j].Path })
			profileOK(t, writeManifest(t.Context(), cfg.Repo, prior))
			files := publishedFiles(t, cfg.Repo)
			_, err = WriteSnapshot(t.Context(), cfg, input, prior)
			profileOK(t, err)
			if !reflect.DeepEqual(files, publishedFiles(t, cfg.Repo)) {
				t.Fatal("unchanged mixed legacy and generated shards were republished")
			}
			renamed, err := WriteShard(cfg, prior, "renamed", second.Path, []byte("7\n"), 1, true)
			profileOK(t, err)
			if renamed.Path != second.Path || renamed.Table != "renamed" {
				t.Fatal("unversioned ciphertext was not reused for a table rename")
			}
		})
	}
}

func TestRefreshReassignsLegacyCiphertextAfterTableChange(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := profileConfig(t, profile)
			record := Shard{Table: "a", Path: "data/items.age", Rows: []int{7}}
			prior, err := WriteSnapshot(t.Context(), cfg, []Shard{record, record}, Manifest{})
			profileOK(t, err)
			if len(prior.Shards) != 2 || prior.Shards[0].Path == prior.Shards[1].Path {
				t.Fatal("expected two distinct ciphertexts")
			}
			// A legacy archive can contain a literal path alongside a generated one.
			profileOK(t, os.Rename(filepath.Join(cfg.Repo, prior.Shards[0].Path), filepath.Join(cfg.Repo, record.Path)))
			prior.Shards[0].Path = record.Path
			generated := prior.Shards[1].Path
			sort.Slice(prior.Shards, func(i, j int) bool { return prior.Shards[i].Path < prior.Shards[j].Path })
			profileOK(t, writeManifest(t.Context(), cfg.Repo, prior))
			before := publishedFiles(t, cfg.Repo)
			delete(before, "manifest.json")

			renamed := record
			renamed.Table = "b"
			next, err := WriteSnapshot(t.Context(), cfg, []Shard{record, renamed}, prior)
			profileOK(t, err)
			want := map[string]string{"a": generated, "b": record.Path}
			for _, entry := range next.Shards {
				if want[entry.Table] != entry.Path {
					t.Fatalf("table %q uses %q, want %q", entry.Table, entry.Path, want[entry.Table])
				}
				delete(want, entry.Table)
			}
			if len(want) != 0 {
				t.Fatalf("missing assignments: %v", want)
			}
			after := publishedFiles(t, cfg.Repo)
			delete(after, "manifest.json")
			if !reflect.DeepEqual(before, after) {
				t.Fatal("refresh replaced reusable ciphertext")
			}
			rows, err := ReadSnapshot(cfg, next)
			profileOK(t, err)
			if len(rows) != 2 || string(rows[0].Plaintext) != "7\n" || string(rows[1].Plaintext) != "7\n" {
				t.Fatal("refreshed rows did not reopen")
			}
		})
	}
}

func TestRepairChecksEachDamagedDuplicateOnce(t *testing.T) {
	cfg := publicationConfig(t)
	shard := Shard{Table: "messages", Path: "data/shared.age", Rows: []int{7}}
	shards := slices.Repeat([]Shard{shard}, 8)
	prior, err := WriteSnapshot(t.Context(), cfg, shards, Manifest{})
	profileOK(t, err)
	for _, entry := range prior.Shards {
		profileOK(t, os.Truncate(filepath.Join(cfg.Repo, entry.Path), 10))
	}
	pool := newShardReuse()
	checked := map[shardCheck]int{}
	pool.verify = func(ctx context.Context, cfg Config, key shardCheck) (int64, bool, error) {
		checked[key]++
		return verifyShard(ctx, cfg, key)
	}
	for range shards {
		_, err := writeShard(t.Context(), cfg, prior, shard.Table, shard.Path, []byte("7\n"), 1, true, pool)
		profileOK(t, err)
	}
	if len(checked) != len(shards) {
		t.Fatalf("checked %d of %d objects", len(checked), len(shards))
	}
	for _, n := range checked {
		if n != 1 {
			t.Fatalf("rechecked a damaged object %d times", n)
		}
	}
}

func TestRefreshReordersOverlappingLogicalAndPhysicalPaths(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := profileConfig(t, profile)
			parent := Shard{Table: "messages", Path: "data/shared.age", Rows: []int{7}}
			prior, err := WriteSnapshot(t.Context(), cfg, []Shard{parent, parent}, Manifest{})
			profileOK(t, err)
			child := parent
			child.Path = prior.Shards[0].Path
			prior, err = WriteSnapshot(t.Context(), cfg, []Shard{parent, parent, child}, prior)
			profileOK(t, err)
			saved := publishedFiles(t, cfg.Repo)
			for _, order := range [][]Shard{{child, parent, parent}, {parent, child, parent}, {parent, parent, child}} {
				_, err = WriteSnapshot(t.Context(), cfg, order, prior)
				profileOK(t, err)
				if !reflect.DeepEqual(saved, publishedFiles(t, cfg.Repo)) {
					t.Fatal("reordering changed an archive with a complete set of reusable objects")
				}
			}
		})
	}
}

func TestRefreshPreservesDirectoriesInPlaceOfCiphertext(t *testing.T) {
	for _, nonempty := range []bool{false, true} {
		name := "empty"
		if nonempty {
			name = "nonempty"
		}
		t.Run(name, func(t *testing.T) {
			cfg := publicationConfig(t)
			input := []Shard{{Table: "items", Path: "data/items.age", Rows: []int{7}}}
			before, err := WriteSnapshot(t.Context(), cfg, input, Manifest{})
			profileOK(t, err)
			path := filepath.Join(cfg.Repo, before.Shards[0].Path)
			profileOK(t, os.Remove(path))
			profileOK(t, os.Mkdir(path, 0o700))
			if nonempty {
				profileOK(t, os.WriteFile(filepath.Join(path, "keep"), []byte("keep"), 0o600))
			}
			original, err := os.Stat(path)
			profileOK(t, err)

			next, err := WriteSnapshot(t.Context(), cfg, input, before)
			profileOK(t, err)
			persisted, err := ReadManifest(cfg.Repo)
			profileOK(t, err)
			if !next.Exported.Equal(persisted.Exported) || !reflect.DeepEqual(next.Shards, persisted.Shards) || len(next.Shards) != 1 || next.Shards[0].Path == before.Shards[0].Path {
				t.Fatal("repair did not publish a fresh record")
			}
			rows, err := ReadSnapshot(cfg, persisted)
			profileOK(t, err)
			if len(rows) != 1 || string(rows[0].Plaintext) != "7\n" {
				t.Fatal("repaired record did not reopen")
			}
			kept, err := os.Stat(path)
			profileOK(t, err)
			if !kept.IsDir() || !os.SameFile(kept, original) {
				t.Fatal("cleanup replaced the pre-existing directory")
			}
			if nonempty {
				body, err := os.ReadFile(filepath.Join(path, "keep"))
				profileOK(t, err)
				if string(body) != "keep" {
					t.Fatal("cleanup changed unrelated directory contents")
				}
			}
		})
	}
}

func TestCleanupLeavesDirectoriesAtObsoleteObjectNames(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data")
	old := filepath.Join(dir, "obsolete.age")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backing"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("obsolete.age/../backing", filepath.Join(dir, "live.age")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	prior := Manifest{Shards: []ShardEntry{{Path: "data/obsolete.age"}}}
	for _, next := range []Manifest{{Shards: []ShardEntry{{Path: "data/live.age"}}}, {}} {
		if err := removePreviousBackupFiles(t.Context(), root, prior, next); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "live.age")); err != nil || string(b) != "content" {
			t.Fatalf("read after cleanup: %q, %v", b, err)
		}
	}
}

func TestManifestRejectsLossyText(t *testing.T) {
	cfg := publicationConfig(t)
	good := Manifest{Format: FormatVersion, Encrypted: true, Counts: map[string]int{"valid": 1, "�": 3}}
	if err := WriteManifest(cfg.Repo, good); err != nil {
		t.Fatal(err)
	}
	if m, err := ReadManifest(cfg.Repo); err != nil || !reflect.DeepEqual(m.Counts, good.Counts) {
		t.Fatalf("valid replacement character did not round-trip: %+v, %v", m.Counts, err)
	}
	before := publishedFiles(t, cfg.Repo)
	bad := string([]byte{0xff})
	cases := map[string]func(*Manifest){
		"recipient":  func(m *Manifest) { m.Recipients = []string{bad} },
		"count key":  func(m *Manifest) { m.Counts = map[string]int{bad: 1, "�": 2} },
		"table":      func(m *Manifest) { m.Shards = []ShardEntry{{Table: bad}} },
		"shard path": func(m *Manifest) { m.Shards = []ShardEntry{{Path: "data/" + bad + ".age"}} },
		"digest":     func(m *Manifest) { m.Shards = []ShardEntry{{SHA256: bad}} },
		"file path":  func(m *Manifest) { m.Files = []FileEntry{{Shard: "data/" + bad + ".age"}} },
	}
	for label, mutate := range cases {
		m := good
		mutate(&m)
		if err := WriteManifest(cfg.Repo, m); err == nil {
			t.Errorf("published an unrepresentable %s", label)
		}
	}
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Fatal("failed writes replaced the previous manifest")
	}
}

func TestWriteManifestPreservesPublicationOnTimestampError(t *testing.T) {
	repo := t.TempDir()
	m := Manifest{Format: FormatVersion, Counts: map[string]int{"old": 1}}
	if err := WriteManifest(repo, m); err != nil {
		t.Fatal(err)
	}
	before := publishedFiles(t, repo)
	m.Exported = time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)
	err := WriteManifest(repo, m)
	var marshalErr *json.MarshalerError
	if !errors.As(err, &marshalErr) || errors.Unwrap(marshalErr) == nil {
		t.Fatalf("expected the timestamp marshaling error and its cause, got %v", err)
	}
	if !reflect.DeepEqual(publishedFiles(t, repo), before) {
		t.Fatal("timestamp error changed the published archive")
	}
	m.Recipients = []string{"bad\xff"}
	if err := WriteManifest(repo, m); err == nil || err.Error() != "backup manifest text must be valid UTF-8" {
		t.Fatalf("expected invalid text to take precedence over the timestamp error, got %v", err)
	}
	if !reflect.DeepEqual(publishedFiles(t, repo), before) {
		t.Fatal("invalid manifest text changed the published archive")
	}
}

func TestRecordWriterRejectsLossyNames(t *testing.T) {
	cfg := publicationConfig(t)
	shard := Shard{Table: "t", Path: "data/t.age", Rows: []string{"one"}}
	first, err := WriteSnapshot(t.Context(), cfg, []Shard{shard}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	before := publishedFiles(t, cfg.Repo)
	bad := string([]byte{0xff})
	for _, update := range []func(*Shard){
		func(s *Shard) { s.Table = bad }, func(s *Shard) { s.CountKey = bad }, func(s *Shard) { s.Path = "data/" + bad + ".age" },
	} {
		next := shard
		update(&next)
		if _, err := WriteSnapshot(t.Context(), cfg, []Shard{next}, first); err == nil {
			t.Errorf("published a lossy shard descriptor")
		}
	}
	if _, err := WriteShard(cfg, Manifest{}, bad, shard.Path, []byte("body"), 1, false); err == nil {
		t.Error("standalone writer accepted an unrepresentable table")
	}
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Fatal("failed writes changed the previous archive")
	}
}

func TestRefreshKeepsCiphertextThroughAlternateSpelling(t *testing.T) {
	cfg := publicationConfig(t)
	shard := Shard{Table: "records", Path: "data/Folder/Items.age", Rows: []string{"stored"}}
	prior, err := WriteSnapshot(t.Context(), cfg, []Shard{shard}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	oldPath := prior.Shards[0].Path
	shard.Path = "data/folder/items.age"
	alternate := strings.Replace(oldPath, "Folder/Items", "folder/items", 1)
	if _, err := os.Stat(filepath.Join(cfg.Repo, alternate)); os.IsNotExist(err) {
		t.Skip("volume distinguishes the fixture spellings")
	} else if err != nil {
		t.Fatal(err)
	}
	prior.Shards[0].Path = alternate
	m, err := WriteSnapshot(t.Context(), cfg, []Shard{shard}, prior)
	if err != nil || len(m.Shards) != 1 || m.Shards[0].Path != alternate {
		t.Fatalf("refresh with an alternate hint: %+v, %v", m, err)
	}
	rows, err := ReadSnapshot(cfg, m)
	if err != nil || len(rows) != 1 || string(rows[0].Plaintext) != "\"stored\"\n" {
		t.Fatalf("read refreshed ciphertext: %+v, %v", rows, err)
	}
}

func TestCleanupRemovesOnlyObsoleteHardLink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "Keep.age")
	if err := os.WriteFile(keep, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "Remove.age")
	if err := os.Link(keep, old); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	spelling := "Keep.age"
	if _, err := os.Lstat(filepath.Join(dir, "keep.age")); err == nil {
		spelling = "keep.age"
	}
	prior := Manifest{Shards: []ShardEntry{{Path: "data/Keep.age"}, {Path: "data/Remove.age"}}}
	next := Manifest{Shards: []ShardEntry{{Path: "data/" + spelling}}}
	if err := removePreviousBackupFiles(t.Context(), root, prior, next); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "content" {
		t.Fatalf("retained entry: %q, %v", b, err)
	}
	if _, err := os.Lstat(old); !os.IsNotExist(err) {
		t.Fatalf("obsolete hard link: %v", err)
	}
}

func TestReuseClaimsEachDirectoryEntryOnce(t *testing.T) {
	for _, mode := range []string{"alternate case", "directory symlink", "hard links"} {
		t.Run(mode, func(t *testing.T) {
			cfg := publicationConfig(t)
			a := Shard{Table: "items", Path: "data/Stored/Items.age", Rows: []string{"one"}}
			prior, err := WriteSnapshot(t.Context(), cfg, []Shard{a}, Manifest{})
			if err != nil {
				t.Fatal(err)
			}
			b := a
			folder := "other"
			if mode == "alternate case" {
				folder = "stored"
			}
			b.Path = strings.Replace(a.Path, "/Stored/", "/"+folder+"/", 1)
			old := prior.Shards[0]
			alias := old
			alias.Path = strings.Replace(old.Path, "/Stored/", "/"+folder+"/", 1)
			altDir := filepath.Join(cfg.Repo, "data", folder)
			switch mode {
			case "alternate case":
				if _, err := os.Stat(filepath.Join(cfg.Repo, alias.Path)); os.IsNotExist(err) {
					t.Skip("volume distinguishes the fixture spellings")
				} else if err != nil {
					t.Fatal(err)
				}
			case "directory symlink":
				if err := os.Symlink("Stored", altDir); err != nil {
					t.Skipf("directory symlinks unavailable: %v", err)
				}
			case "hard links":
				if err := os.Mkdir(altDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(filepath.Join(cfg.Repo, old.Path), filepath.Join(cfg.Repo, alias.Path)); err != nil {
					t.Skipf("hard links unavailable: %v", err)
				}
			}
			prior.Shards = append(prior.Shards, alias)
			bad := Shard{Table: "bad", Path: "data/bad.age", Rows: make(chan int)}
			if _, err := WriteSnapshot(t.Context(), cfg, []Shard{a, b, bad}, prior); err == nil {
				t.Fatal("accepted unencodable rows")
			}
			if _, err := ReadSnapshot(cfg, prior); err != nil {
				t.Fatalf("rollback removed a reused object: %v", err)
			}
			got, err := WriteSnapshot(t.Context(), cfg, []Shard{a, b}, prior)
			if err != nil || len(got.Shards) != 2 {
				t.Fatalf("refresh: %+v, %v", got, err)
			}
			reused := 0
			for _, e := range got.Shards {
				if e.Path == old.Path || e.Path == alias.Path {
					reused++
				}
			}
			want := 1
			if mode == "hard links" {
				want = 2
			}
			if reused != want {
				t.Errorf("reused %d spellings, want %d", reused, want)
			}
			if rows, err := ReadSnapshot(cfg, got); err != nil || len(rows) != 2 {
				t.Fatalf("read returned %d rows: %v", len(rows), err)
			}
		})
	}
}

func TestUnretainedBackupPathsExcludesDirectoryWithoutRetainedObjects(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "obsolete.age")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	stale, err := unretainedBackupPaths(t.Context(), filepath.Dir(dir), nil, []string{dir})
	if err != nil || len(stale) != 0 {
		t.Fatalf("directory selected for cleanup: %v, %v", stale, err)
	}
}
