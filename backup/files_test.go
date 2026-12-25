package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/openclaw/crawlkit/mirror"
)

func TestCollectFilesUsesSelectedSourceDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX parent components")
	}
	base := t.TempDir()
	t.Chdir(base)
	for _, dir := range []string{"physical/child", "physical/media", "media"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("physical/child", "link"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("physical/media/sample", []byte("selected"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("media/sample", []byte("neighbor"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("media", "physical/alias"); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"link/../media", base + "/link/../media/."} {
		files, err := CollectFiles(t.Context(), root, "assets")
		if err != nil || len(files) != 1 || files[0].Path != "assets/sample" {
			t.Fatalf("collect %q: %+v, %v", root, files, err)
		}
		data, err := os.ReadFile(files[0].Source)
		if err != nil || string(data) != "selected" {
			t.Fatalf("source %q: %q, %v", files[0].Source, data, err)
		}
	}
	for _, root := range []string{"missing/../media", "link/../alias/."} {
		if files, err := CollectFiles(t.Context(), root, "assets"); err != nil || len(files) != 0 {
			t.Fatalf("collect %q: %+v, %v", root, files, err)
		}
	}
	if _, err := CollectFiles(t.Context(), "link/../media/sample/.", "assets"); err == nil {
		t.Fatal("accepted a directory-only spelling of a regular file")
	}
	if err := os.Chmod("physical/child", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod("physical/child", 0o700) })
	if _, err := os.Stat("link/../media"); os.IsPermission(err) {
		if _, err := CollectFiles(t.Context(), "link/../media", "assets"); !os.IsPermission(err) {
			t.Fatalf("collect from an inaccessible root: %v", err)
		}
		if err := RemoveStaleShards("link/../media", nil); !os.IsPermission(err) {
			t.Fatalf("prune inaccessible archive: %v", err)
		}
		dir := newRestoreDirectory("link/../missing")
		if _, err := dir.target("sample"); !os.IsPermission(err) {
			t.Fatalf("prepare inaccessible restore root: %v", err)
		}
		if _, err := os.Stat("physical/missing"); !os.IsNotExist(err) {
			t.Fatalf("unexpected restore root: %v", err)
		}
	}
}

func TestRestoreFilesUsesSelectedDestinationDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX parent components")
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
	source := filepath.Join(base, "source")
	if err := os.WriteFile(source, []byte("restored"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(base, "archive"), Identity: filepath.Join(base, "identity")}
	recipient, err := EnsureIdentity(cfg.Identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Recipients = []string{recipient}
	manifest, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, []File{{Path: "media/sample", Source: source}}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	count, err := RestoreFiles(t.Context(), cfg, manifest, link+"/../restore")
	if err != nil || count != 1 {
		t.Fatalf("restore count = %d, %v", count, err)
	}
	data, err := os.ReadFile(filepath.Join(base, "physical", "restore", "media", "sample"))
	if err != nil || string(data) != "restored" {
		t.Fatalf("selected destination: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(base, "restore")); !os.IsNotExist(err) {
		t.Fatalf("neighbor destination: %v", err)
	}
	if err := os.Symlink("restore", filepath.Join(base, "physical", "alias")); err != nil {
		t.Fatal(err)
	}
	if count, err := RestoreFiles(t.Context(), cfg, manifest, link+"/../alias"); count != 0 || err == nil {
		t.Fatalf("terminal symlink restore count = %d, %v", count, err)
	}
}

func TestRestoreFileRejectsOversizedPayloadBeforeReadingItAll(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	key, err := os.ReadFile(cfg.Identity)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := parseIdentity(key)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 1024*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	ciphertext, _, err := encryptShardContext(ctx, payload, cfg.Recipients)
	if err != nil {
		t.Fatal(err)
	}
	reader := bytes.NewReader(ciphertext)
	root := t.TempDir()
	target := filepath.Join(root, "file.bin")
	if err := os.WriteFile(target, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := fileIndexRecord{Path: "file.bin", Size: 1, SHA256: SHA256Hex(payload)}
	if _, err := restoreFile(ctx, identity, reader, newRestoreDirectory(root), record.Path, record); err == nil {
		t.Fatal("oversized payload was accepted")
	}
	if consumed := len(ciphertext) - reader.Len(); consumed > len(ciphertext)/2 {
		t.Errorf("read %d of %d encrypted bytes despite a one-byte declared size", consumed, len(ciphertext))
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "previous" {
		t.Fatalf("previous target changed: %q, %v", got, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("failed restore leaked temporary files: %v, %v", entries, err)
	}
}

func TestRestoreFileChecksExactSizeAndAuthenticatedEOF(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	key, err := os.ReadFile(cfg.Identity)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := parseIdentity(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, payload string
		size          int64
		corrupt       bool
		wantError     bool
	}{
		{name: "empty"},
		{name: "exact", payload: "content", size: 7},
		{name: "short", payload: "content", size: 8, wantError: true},
		{name: "long", payload: "content", size: 6, wantError: true},
		{name: "damaged tail", payload: "content", size: 7, corrupt: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ciphertext, _, err := encryptShardContext(ctx, []byte(tc.payload), cfg.Recipients)
			if err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				ciphertext[len(ciphertext)-1] ^= 1
			}
			root := t.TempDir()
			record := fileIndexRecord{Path: "file.bin", Size: tc.size, SHA256: SHA256Hex([]byte(tc.payload))}
			_, err = restoreFile(ctx, identity, bytes.NewReader(ciphertext), newRestoreDirectory(root), record.Path, record)
			if (err != nil) != tc.wantError {
				t.Fatalf("restore error = %v, want error = %v", err, tc.wantError)
			}
			got, readErr := os.ReadFile(filepath.Join(root, record.Path))
			if tc.wantError {
				if !os.IsNotExist(readErr) {
					t.Fatalf("invalid payload was published: %q, %v", got, readErr)
				}
			} else if readErr != nil || string(got) != tc.payload {
				t.Fatalf("restored content = %q, %v", got, readErr)
			}
		})
	}
}

func TestEncryptedSnapshotFilesDeduplicateAndRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if runtime.GOOS != "windows" {
		if err := os.MkdirAll(filepath.Join(source, "nested"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"photo.jpg", filepath.Join("nested", "copy.jpg")} {
			if err := os.WriteFile(filepath.Join(source, name), []byte("neighbor media"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		source += " "
	}
	if err := os.MkdirAll(filepath.Join(source, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"photo.jpg", filepath.Join("nested", "copy.jpg")} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("same private media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(source, "photo.jpg"), filepath.Join(source, "linked.jpg")); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	files, err := CollectFiles(ctx, source, "media")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("collected files = %#v", files)
	}
	if files[0].Source != filepath.Join(source, "nested", "copy.jpg") || files[1].Source != filepath.Join(source, "photo.jpg") {
		t.Fatalf("collected files lost literal root: %#v", files)
	}
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	if err := os.MkdirAll(cfg.Repo, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != 2 || manifest.Files[0].Shard != manifest.Files[1].Shard {
		t.Fatalf("files were not content-deduplicated: %#v", manifest.Files)
	}
	manifestBody, err := os.ReadFile(filepath.Join(cfg.Repo, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manifestBody), "photo.jpg") || strings.Contains(string(manifestBody), "copy.jpg") {
		t.Fatalf("manifest exposes logical media paths: %s", manifestBody)
	}
	if strings.Contains(string(manifestBody), SHA256Hex([]byte("same private media"))) {
		t.Fatalf("manifest exposes plaintext media hash: %s", manifestBody)
	}
	ciphertext, err := os.ReadFile(filepath.Join(cfg.Repo, filepath.FromSlash(manifest.Files[0].Shard)))
	if err != nil {
		t.Fatal(err)
	}
	if string(ciphertext) == "same private media" {
		t.Fatal("backup file was stored as plaintext")
	}
	if err := RemoveStaleShards(cfg.Repo, manifest.Shards); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Repo, filepath.FromSlash(manifest.Files[0].Shard))); err != nil {
		t.Fatalf("legacy stale cleanup removed file bundle object: %v", err)
	}
	second, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !EquivalentManifest(manifest, second) || !second.Exported.Equal(manifest.Exported) {
		t.Fatalf("unchanged files rewrote manifest: %#v", second)
	}
	publicOnly := cfg
	publicOnly.Identity = ""
	publicOnly.Repo = filepath.Join(dir, "public-only")
	if err := os.MkdirAll(publicOnly.Repo, 0o700); err != nil {
		t.Fatal(err)
	}
	withoutReuse, err := WriteSnapshotWithFiles(ctx, publicOnly, nil, files, manifest)
	if err != nil {
		t.Fatalf("public-recipient-only writer should re-encrypt files: %v", err)
	}
	if len(withoutReuse.Files) != len(files) {
		t.Fatalf("public-only file manifest = %#v", withoutReuse.Files)
	}
	withoutFiles, err := WriteSnapshotWithFiles(ctx, publicOnly, nil, nil, withoutReuse)
	if err != nil {
		t.Fatalf("removing files should not require an identity: %v", err)
	}
	if len(withoutFiles.Files) != 0 {
		t.Fatalf("removed file manifest = %#v", withoutFiles.Files)
	}
	restoreRoot := filepath.Join(dir, "restore")
	neighborPhoto := filepath.Join(restoreRoot, "media", "photo.jpg")
	if runtime.GOOS != "windows" {
		if err := os.MkdirAll(filepath.Dir(neighborPhoto), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(neighborPhoto, []byte("neighbor restore"), 0o600); err != nil {
			t.Fatal(err)
		}
		restoreRoot += " "
	}
	if err := os.MkdirAll(restoreRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	count, err := RestoreFiles(ctx, cfg, manifest, restoreRoot)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("restored files = %d", count)
	}
	if runtime.GOOS != "windows" {
		if body, err := os.ReadFile(neighborPhoto); err != nil || string(body) != "neighbor restore" {
			t.Fatalf("restore changed neighboring root: %q, %v", body, err)
		}
	} else {
		for _, test := range []struct {
			name, source, target string
		}{
			{"root-space", source + " ", restoreRoot + " "},
			{"root-dot", source + ".", restoreRoot + "."},
			{"parent-space", filepath.Join(dir+" ", "source"), filepath.Join(dir+" ", "restore")},
			{"parent-dot", filepath.Join(dir+".", "source"), filepath.Join(dir+".", "restore")},
		} {
			t.Run(test.name, func(t *testing.T) {
				const diagnostic = "ambiguous trailing spaces or dots on Windows"
				if _, err := CollectFiles(ctx, test.source, "media"); err == nil || !strings.Contains(err.Error(), diagnostic) {
					t.Fatalf("ambiguous collection root error = %v", err)
				}
				if _, err := RestoreFiles(ctx, cfg, manifest, test.target); err == nil || !strings.Contains(err.Error(), diagnostic) {
					t.Fatalf("ambiguous restore root error = %v", err)
				}
				if body, err := os.ReadFile(neighborPhoto); err != nil || string(body) != "same private media" {
					t.Fatalf("rejected restore changed canonical file: %q, %v", body, err)
				}
			})
		}
	}
	for _, name := range []string{filepath.Join("media", "photo.jpg"), filepath.Join("media", "nested", "copy.jpg")} {
		body, err := os.ReadFile(filepath.Join(restoreRoot, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != "same private media" {
			t.Fatalf("restored %s = %q", name, body)
		}
	}
	photo := filepath.Join(restoreRoot, "media", "photo.jpg")
	if err := os.WriteFile(photo, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreFiles(ctx, cfg, manifest, restoreRoot); err != nil {
		t.Fatalf("repeat restore: %v", err)
	}
	if body, err := os.ReadFile(photo); err != nil || string(body) != "same private media" {
		t.Fatalf("repeat restored photo = %q err=%v", body, err)
	}
	confinedRoot := filepath.Join(dir, "confined")
	if err := os.MkdirAll(confinedRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreFilesUnder(ctx, cfg, manifest, confinedRoot, "attachments"); err == nil {
		t.Fatal("restore outside required prefix should fail")
	}
}

func TestRestoreFilesRejectsUnsafePaths(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	identity := filepath.Join(dir, "age.key")
	if _, err := EnsureIdentity(identity); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: dir, Identity: identity}
	if _, err := newRestoreDirectory(filepath.Join(dir, "restore")).target("../escape"); err == nil {
		t.Fatal("unsafe restore path should fail")
	}

	source := filepath.Join(dir, "source")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "file"), []byte("body"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := CollectFiles(ctx, source, "media")
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := RecipientFromIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Recipients = []string{recipient}
	manifest, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	restoreRoot := filepath.Join(dir, "target")
	outside := filepath.Join(dir, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(restoreRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, outside, filepath.Join(restoreRoot, "media"))
	if _, err := RestoreFiles(ctx, cfg, manifest, restoreRoot); err == nil {
		t.Fatal("symlinked restore directory should fail")
	}
}

func TestCollectFilesPreservesWhitespaceAndRejectsSwappedSymlink(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root := filepath.Join(dir, "source")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"name"}
	if runtime.GOOS != "windows" {
		names = append(names, "name ")
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := CollectFiles(ctx, root, "media")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(names) || files[0].Path != "media/name" || (runtime.GOOS != "windows" && files[1].Path != "media/name ") {
		t.Fatalf("whitespace paths changed: %#v", files)
	}

	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, []byte("outside secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(files[0].Source); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, outside, files[0].Source)
	identity := filepath.Join(dir, "age.key")
	recipient, err := EnsureIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Repo: filepath.Join(dir, "repo"), Identity: identity, Recipients: []string{recipient}}
	if _, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{}); err == nil {
		t.Fatal("symlink-swapped source should fail")
	}
	if _, err := os.Stat(filepath.Join(cfg.Repo, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("failed backup wrote a manifest: %v", err)
	}
}

func symlinkOrSkip(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func TestWriteSnapshotRejectsReservedFileIndexNamespace(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name      string
		shard     Shard
		wantError string
	}{
		{"reserved-table", Shard{Table: fileIndexTable, Path: "data/custom.jsonl.gz.age", Rows: []row{}}, "backup shard uses reserved file index namespace"},
		{"file-index", Shard{Table: "custom", Path: fileIndexPath, Rows: []row{}}, "backup shard uses reserved file index namespace"},
		{"file-object", Shard{Table: "custom", Path: "data/files/aa/custom.gz.age", Rows: []row{}}, "backup shard uses reserved file index namespace"},
		{"backslashes", Shard{Table: "custom", Path: `data\files\index.jsonl.gz.age`, Rows: []row{}}, "invalid backup shard path"},
		{"mixed-separators", Shard{Table: "custom", Path: `data/files\index.jsonl.gz.age`, Rows: []row{}}, "invalid backup shard path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := WriteSnapshotWithFiles(ctx, Config{}, []Shard{tt.shard}, nil, Manifest{})
			if want := tt.wantError + ": " + tt.shard.Path; err == nil || err.Error() != want {
				t.Fatalf("error = %v, want %q", err, want)
			}
		})
	}
}

func TestRestoreValidatesAllFileMetadataBeforeWriting(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	source := t.TempDir()
	files := []File{
		{Path: "attachments/first.txt", Source: filepath.Join(source, "first")},
		{Path: "other/second.txt", Source: filepath.Join(source, "second")},
	}
	for _, file := range files {
		if err := os.WriteFile(file.Source, []byte("backup "+file.Path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != 2 {
		t.Fatalf("backup file count = %d", len(manifest.Files))
	}
	for _, tc := range []struct {
		name, prefix, diagnostic string
		badShard                 string
	}{
		{name: "later prefix mismatch", prefix: "attachments", diagnostic: "outside required prefix"},
		{name: "later invalid shard", diagnostic: "escapes backup root", badShard: "../escape.age"},
		{name: "later shard contains NUL", diagnostic: "invalid backup shard path", badShard: "data/bad\x00.age"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := manifest
			current.Files = append([]FileEntry(nil), manifest.Files...)
			if tc.badShard != "" {
				current.Files[1].Shard = tc.badShard
			}
			target := t.TempDir()
			if err := os.Mkdir(filepath.Join(target, "attachments"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, "attachments", "first.txt"), []byte("existing target"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := publishedFiles(t, target)
			count, err := RestoreFilesUnder(ctx, cfg, current, target, tc.prefix)
			if count != 0 || err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("restore count=%d err=%v, want metadata rejection", count, err)
			}
			if !reflect.DeepEqual(before, publishedFiles(t, target)) {
				t.Fatal("metadata rejection changed an earlier target file")
			}
		})
	}
}

func TestBackupRejectsUnrepresentableFilePaths(t *testing.T) {
	ctx := context.Background()
	cfg := publicationConfig(t)
	source := filepath.Join(t.TempDir(), "payload")
	if err := os.WriteFile(source, []byte("archive bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"media/a\xff", "media/a\x00"} {
		files := []File{{Path: name, Source: source}}
		if _, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{}); err == nil {
			t.Errorf("published unrepresentable file path %q", name)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.Repo, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("unexpected manifest after rejected writes: %v", err)
	}
}

func TestRestoreReportsFilesPublishedBeforeFailure(t *testing.T) {
	ctx := t.Context()
	cfg := publicationConfig(t)
	opts := mirror.Options{RepoPath: cfg.Repo}
	if err := mirror.EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	var files []File
	for _, name := range []string{"first", "second"} {
		path := filepath.Join(source, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, File{Path: name, Source: path})
	}
	manifest, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Repo, manifest.Files[1].Shard), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.Commit(ctx, opts, "archive with one damaged file"); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"local", "historical"} {
		t.Run(mode, func(t *testing.T) {
			target := t.TempDir()
			if err := os.WriteFile(filepath.Join(target, "second"), []byte("previous"), 0o600); err != nil {
				t.Fatal(err)
			}
			var count int
			var err error
			if mode == "local" {
				count, err = RestoreFiles(ctx, cfg, manifest, target)
			} else {
				var commit string
				count, commit, err = RestoreFilesAt(ctx, cfg, opts, manifest, "HEAD", target)
				if commit != "" {
					t.Errorf("partial restore returned commit %q, want empty", commit)
				}
			}
			if err == nil || count != 1 {
				t.Errorf("partial restore = %d, %v; want one published file and an error", count, err)
			}
			for name, want := range map[string]string{"first": "first", "second": "previous"} {
				if b, err := os.ReadFile(filepath.Join(target, name)); err != nil || string(b) != want {
					t.Errorf("%s = %q, %v; want %q", name, b, err, want)
				}
			}
		})
	}
}

func TestRestoreKeepsDistinctLogicalNames(t *testing.T) {
	for _, names := range [][]string{{"A", "a"}, {"ά", "α\u0301"}} {
		t.Run(names[0], func(t *testing.T) { testDistinctRestoreNames(t, names) })
	}
}

func testDistinctRestoreNames(t *testing.T, names []string) {
	ctx := t.Context()
	cfg := publicationConfig(t)
	opts := mirror.Options{RepoPath: cfg.Repo}
	if err := mirror.EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	var files []File
	for _, name := range names {
		source := filepath.Join(t.TempDir(), "source")
		if err := os.WriteFile(source, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, File{Path: name, Source: source})
	}
	manifest, err := WriteSnapshotWithFiles(ctx, cfg, nil, files, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.Commit(ctx, opts, "record case-sensitive names"); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"local", "historical"} {
		t.Run(mode, func(t *testing.T) {
			target := t.TempDir()
			probe := t.TempDir()
			if err := os.WriteFile(filepath.Join(probe, names[0]), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(filepath.Join(probe, names[1]))
			folds := err == nil
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			var count int
			if mode == "local" {
				count, err = RestoreFiles(ctx, cfg, manifest, target)
			} else {
				count, _, err = RestoreFilesAt(ctx, cfg, opts, manifest, "HEAD", target)
			}
			wantCount := 2
			if folds {
				wantCount = 1
			}
			if (err != nil) != folds || count != wantCount {
				t.Errorf("case folding=%v: restore count=%d, err=%v", folds, count, err)
			}
			for _, file := range files[:wantCount] {
				body, err := os.ReadFile(filepath.Join(target, file.Path))
				if err != nil || string(body) != file.Path {
					t.Errorf("%s contains %q, %v", file.Path, body, err)
				}
			}
		})
	}
}

func TestRestoreDirectoryChecksExistingSpelling(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Photo"), []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "Media"), 0o700); err != nil {
		t.Fatal(err)
	}
	d := newRestoreDirectory(root)
	_, probe := os.Stat(filepath.Join(root, "PHOTO"))
	if probe != nil && !os.IsNotExist(probe) {
		t.Fatal(probe)
	}
	for _, path := range []string{"photo", "media/item"} {
		_, err := d.target(path)
		if (err != nil) != (probe == nil) {
			t.Errorf("path %q: lookup probe %v, target error %v", path, probe, err)
		}
	}
}

func TestRestoreDirectoryRejectsAmbiguousWindowsTargets(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Win32 path rules")
	}
	for _, logical := range []string{"item.", "item ", "dir./name", "dir /name", "file:stream", "media/CON"} {
		root := filepath.Join(t.TempDir(), "restore")
		if _, err := newRestoreDirectory(root).target(logical); err == nil {
			t.Errorf("accepted destination %q", logical)
		}
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Errorf("destination %q created its root: %v", logical, err)
		}
	}
}

func TestRestoreDirectoryAllowsHardLinkedNames(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	if err := os.WriteFile(first, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, filepath.Join(root, "second")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	d := newRestoreDirectory(root)
	for _, name := range []string{"first", "second"} {
		if _, err := d.target(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestoreDirectoryRefreshesRenamedEntries(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "Photo")
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := newRestoreDirectory(root)
	if _, err := d.target("Photo"); err != nil {
		t.Fatal(err)
	}
	lower := filepath.Join(root, "photo")
	if _, err := os.Stat(lower); os.IsNotExist(err) {
		t.Skip("case-sensitive filesystem")
	} else if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	// Make the change in spelling unambiguous even if the volume treats
	// renaming a file directly onto its case alias as a no-op.
	intermediate := filepath.Join(root, "intermediate")
	if err := os.Rename(old, intermediate); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(intermediate, lower); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if err := os.Chtimes(root, before.ModTime(), before.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.target("Photo"); err == nil {
		t.Fatal("cached spelling allowed an alias after a rename")
	}
}

func TestRestoreDirectoryCanCreateWithoutListingParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory permissions")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	checkRestoreWithoutListing(t, root)
}

func checkRestoreWithoutListing(t *testing.T, root string) {
	t.Helper()
	cfg := publicationConfig(t)
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, []File{{Path: "fresh/item", Source: source}}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if count, err := RestoreFiles(t.Context(), cfg, manifest, root); count != 1 || err != nil {
		t.Fatalf("restore = %d, %v", count, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "fresh", "item")); err != nil || string(data) != "contents" {
		t.Fatalf("restored bytes = %q, %v", data, err)
	}
}

func TestRestoreStageNameDiffersFromDestination(t *testing.T) {
	for _, name := range []string{".r-123", "..r-123"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stage, err := createRestoreStage(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := stage.Close(); err != nil {
				t.Fatal(err)
			}
			if got := filepath.Dir(stage.Name()); got != dir {
				t.Fatalf("stage directory = %q, want %q", got, dir)
			}
			base := filepath.Base(stage.Name())
			stageDots := len(base) - len(strings.TrimLeft(base, "."))
			targetDots := len(name) - len(strings.TrimLeft(name, "."))
			if stageDots == 0 || stageDots == targetDots {
				t.Fatalf("stage %q must be hidden and have a different leading dot count from target %q", base, name)
			}
		})
	}
}

func longAttachmentName(t *testing.T, target string) string {
	t.Helper()
	for n := 255; n > 0; n-- {
		name := strings.Repeat("a", n)
		path := filepath.Join(target, name)
		err := os.WriteFile(path, nil, 0o600)
		if err == nil {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			return name
		}
		// ERROR_FILENAME_EXCED_RANGE is the native Win32 length error.
		if errors.Is(err, syscall.ENAMETOOLONG) || (runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(206))) {
			continue
		}
		t.Fatal(err)
	}
	t.Fatal("volume did not accept a one-byte attachment name")
	return ""
}

func TestRestoreReplacesLongAttachmentName(t *testing.T) {
	target := t.TempDir()
	name := longAttachmentName(t, target)
	dest := filepath.Join(target, name)
	if err := os.WriteFile(dest, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := publicationConfig(t)
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, []File{{Path: name, Source: source}}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := RestoreFiles(t.Context(), cfg, m, target); err != nil || n != 1 {
		t.Fatalf("restore = %d, %v", n, err)
	}
	b, err := os.ReadFile(dest)
	if err != nil || string(b) != "replacement" {
		t.Fatalf("restored file = %q, %v", b, err)
	}
}

func TestPruneUsesResolvedManifestAndAttachmentNames(t *testing.T) {
	root := t.TempDir()
	files := filepath.Join(root, "data", "Files")
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(root, "data", "Keep.age")
	stale := filepath.Join(root, "data", "old.age")
	attachment := filepath.Join(files, "attachment.age")
	for _, path := range []string{keep, stale, attachment} {
		if err := os.WriteFile(path, []byte("object"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name := "Keep.age"
	if _, err := os.Stat(filepath.Join(root, "data", "keep.age")); err == nil {
		name = "keep.age"
	}
	_, reservedErr := os.Stat(filepath.Join(root, "data", "files"))
	if err := RemoveStaleShards(root, []ShardEntry{{Path: " data/" + name + " "}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("retained path: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale shard: %v", err)
	}
	_, err := os.Stat(attachment)
	if reservedErr == nil && err != nil || os.IsNotExist(reservedErr) && !os.IsNotExist(err) {
		t.Fatalf("attachment directory lookup: %v, object after prune: %v", reservedErr, err)
	}
}

func TestPruneKeepsCiphertextReadThroughLinks(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(data, "object.age")
	if err := os.WriteFile(payload, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{{"object.age", "middle.age"}, {"middle.age", "selected.age"}} {
		if err := os.Symlink(link[0], filepath.Join(data, link[1])); err != nil {
			t.Skipf("file symlinks unavailable: %v", err)
		}
	}
	if err := os.Symlink(".", filepath.Join(data, "directory.age")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	if err := RemoveStaleShards(root, []ShardEntry{{Path: "data/directory.age/selected.age"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(data, "directory.age", "selected.age")); err != nil || string(got) != "content" {
		t.Fatalf("retained ciphertext: %q, %v", got, err)
	}
}

func TestPruneProtectsAttachmentsWhenFilesIsTheDataRoot(t *testing.T) {
	cfg := publicationConfig(t)
	data := filepath.Join(cfg.Repo, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(data, "files")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	source := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(source, []byte("attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, []File{{Path: "file", Source: source}}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards(cfg.Repo, m.Shards); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if n, err := RestoreFiles(t.Context(), cfg, m, dir); err != nil || n != 1 {
		t.Fatalf("restore after pruning = %d, %v", n, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "file")); err != nil || string(got) != "attachment" {
		t.Fatalf("restored attachment = %q, %v", got, err)
	}
}

func TestPruneUnlinksOnlyUnusedSymlinks(t *testing.T) {
	for _, retained := range []bool{false, true} {
		root := t.TempDir()
		data := filepath.Join(root, "data")
		folder := filepath.Join(data, "folder")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "object.age"), []byte("object"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, pair := range [][2]string{{"folder", "unused.age"}, {"cycle.age", "cycle.age"}, {"folder", "used.age"}} {
			if err := os.Symlink(pair[0], filepath.Join(data, pair[1])); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}
		var keep []ShardEntry
		if retained {
			keep = []ShardEntry{{Path: "data/used.age/object.age"}}
		}
		if err := RemoveStaleShards(root, keep); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"unused.age", "cycle.age"} {
			if _, err := os.Lstat(filepath.Join(data, name)); !os.IsNotExist(err) {
				t.Errorf("obsolete link %q survived: %v", name, err)
			}
		}
		_, err := os.Lstat(filepath.Join(data, "used.age"))
		if retained && err != nil || !retained && !os.IsNotExist(err) {
			t.Errorf("retained = %v, directory link lookup = %v", retained, err)
		}
		if retained {
			if b, err := os.ReadFile(filepath.Join(data, "used.age", "object.age")); err != nil || string(b) != "object" {
				t.Fatalf("read retained shard: %q, %v", b, err)
			}
		}
	}
}

func TestPruneKeepsPublishedAttachmentStorageLinks(t *testing.T) {
	cfg := publicationConfig(t)
	data := filepath.Join(cfg.Repo, "data")
	files := filepath.Join(data, "files")
	if err := os.MkdirAll(filepath.Join(files, "store"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("files/store", filepath.Join(data, "bridge.age")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	if err := os.Symlink("../bridge.age", filepath.Join(files, "objects")); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "attachment")
	if err := os.WriteFile(source, []byte("retained"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, []File{{Path: "picture", Source: source}}, Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards(cfg.Repo, m.Shards); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if n, err := RestoreFiles(t.Context(), cfg, m, dest); n != 1 || err != nil {
		t.Fatalf("restore after pruning = %d, %v", n, err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "picture")); err != nil || string(b) != "retained" {
		t.Fatalf("restored attachment = %q, %v", b, err)
	}
}

func TestRestoreKeepsLongAttachmentSpellingsDistinct(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		cfg := profileConfig(t, profile)
		source := filepath.Join(t.TempDir(), "source")
		if err := os.WriteFile(source, []byte("replacement"), 0o600); err != nil {
			t.Fatal(err)
		}
		name := longAttachmentName(t, t.TempDir())
		m, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, []File{{Path: name, Source: source}}, Manifest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, stored := range []string{name, strings.ToUpper(name)} {
			target := t.TempDir()
			previous := filepath.Join(target, stored)
			if err := os.WriteFile(previous, []byte("previous"), 0o600); err != nil {
				t.Fatal(err)
			}
			requested := filepath.Join(target, name)
			_, err := os.Stat(requested)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			alias := stored != name && err == nil
			count, err := RestoreFiles(t.Context(), cfg, m, target)
			if alias {
				if count != 0 || err == nil {
					t.Fatalf("profile %q published through a long-name alias: %d, %v", profile, count, err)
				}
			} else if count != 1 || err != nil {
				t.Fatalf("profile %q long-name restore: %d, %v", profile, count, err)
			}
			want := "previous"
			if stored == name {
				want = "replacement"
			}
			if got, err := os.ReadFile(previous); err != nil || string(got) != want {
				t.Fatalf("profile %q stored name contains %q, %v; want %q", profile, got, err, want)
			}
			if !alias {
				if got, err := os.ReadFile(requested); err != nil || string(got) != "replacement" {
					t.Fatalf("profile %q requested name contains %q, %v", profile, got, err)
				}
			}
		}
	}
}

func TestPrunePreservesDataBelowAttachmentRoot(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "files", "..")
		cmd.Dir = data
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create attachment directory junction: %v: %s", err, out)
		}
	} else if err := os.Symlink("..", filepath.Join(data, "files")); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(data, "unclaimed.age")
	if err := os.WriteFile(name, []byte("attachment"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards(root, nil); err != nil {
		t.Fatal(err)
	}
	viaFiles := filepath.Join(data, "files", "data", "unclaimed.age")
	if contents, err := os.ReadFile(viaFiles); err != nil || string(contents) != "attachment" {
		t.Fatalf("reserved attachment after pruning = %q, %v", contents, err)
	}
}
