package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openclaw/crawlkit/internal/filelock"
	"github.com/openclaw/crawlkit/internal/pathjoin"
)

const (
	FormatVersion    = 1
	maxJSONLRowBytes = 16 * 1024 * 1024
)

type Config struct {
	CryptoProfile CryptoProfile `json:"crypto_profile,omitempty"`
	Repo          string
	Identity      string
	Recipients    []string
}

type Manifest struct {
	CryptoProfile CryptoProfile  `json:"crypto_profile,omitempty"`
	Format        int            `json:"format"`
	Encrypted     bool           `json:"encrypted"`
	Exported      time.Time      `json:"exported"`
	Recipients    []string       `json:"recipients,omitempty"`
	Counts        map[string]int `json:"counts"`
	Shards        []ShardEntry   `json:"shards"`
	Files         []FileEntry    `json:"files,omitempty"`
}

type Shard struct {
	Table    string
	CountKey string
	Path     string
	Rows     any
}

type ShardEntry struct {
	Table  string `json:"table"`
	Path   string `json:"path"`
	Rows   int    `json:"rows"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type FileEntry struct {
	Shard string `json:"shard"`
	Bytes int64  `json:"bytes"`
}

type DecodedShard struct {
	Entry     ShardEntry
	Plaintext []byte
}

func WriteSnapshot(ctx context.Context, cfg Config, shards []Shard, old Manifest) (Manifest, error) {
	return WriteSnapshotWithFiles(ctx, cfg, shards, nil, old)
}

// WriteSnapshotWithFiles publishes immutable objects followed by the manifest.
// Writers for the same root are excluded by a persistent OS lock. After the
// manifest commits, a cleanup error returns the populated committed manifest.
func WriteSnapshotWithFiles(ctx context.Context, cfg Config, shards []Shard, files []File, old Manifest) (result Manifest, resultErr error) {
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	if err := ValidateWriteProfile(cfg); err != nil {
		return Manifest{}, err
	}
	if err := validatePriorProfile(cfg.CryptoProfile, old); err != nil {
		return Manifest{}, err
	}
	if err := validateArchiveRoot(cfg); err != nil {
		return Manifest{}, err
	}
	format, _ := FormatForProfile(cfg.CryptoProfile)
	for _, shard := range shards {
		if !utf8.ValidString(shard.Table) || !utf8.ValidString(shard.CountKey) {
			return Manifest{}, fmt.Errorf("backup table and count key must be valid UTF-8")
		}
		cleanPath, err := cleanShardPath(shard.Path)
		if err != nil {
			return Manifest{}, err
		}
		if shard.Table == fileIndexTable || cleanPath == "data/files" || strings.HasPrefix(cleanPath, "data/files/") {
			return Manifest{}, fmt.Errorf("backup shard uses reserved file index namespace: %s", shard.Path)
		}
	}
	repo, err := makeArchiveDir(cfg.Repo, 0o700)
	if err != nil {
		return Manifest{}, err
	}
	cfg.Repo = repo
	lock, err := filelock.Acquire(filepath.Join(cfg.Repo, ".crawlkit-backup.lock"))
	if err != nil {
		return Manifest{}, fmt.Errorf("lock backup writer: %w", err)
	}
	defer lock.Close()
	if err := validateArchiveRoot(cfg); err != nil {
		return Manifest{}, err
	}
	current, err := ReadManifest(cfg.Repo)
	currentExists := err == nil
	if currentExists {
		if profileErr := validateCurrentProfile(cfg.CryptoProfile, current); profileErr != nil {
			return Manifest{}, profileErr
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Manifest{}, err
	}
	var created []string
	recordCreated := func(rel string) { created = append(created, rel) }
	pool := newShardReuse()
	var written []*ShardEntry
	recordShard := func(entry *ShardEntry) {
		written = append(written, entry)
		if pool.assigned[pool.names[entry.Path]] == nil {
			recordCreated(entry.Path)
		}
	}
	committed := false
	defer func() {
		if !committed {
			for _, rel := range created {
				target, err := ResolveShardPath(cfg.Repo, rel)
				if err == nil {
					err = os.Remove(target)
				}
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					resultErr = errors.Join(resultErr, fmt.Errorf("remove unpublished backup object: %w", err))
				}
			}
		}
	}()
	recipients := normalizedStrings(cfg.Recipients)
	reuseEncrypted := sameStrings(old.Recipients, recipients)
	manifest := Manifest{
		Format:        format,
		CryptoProfile: cfg.CryptoProfile,
		Encrypted:     true,
		Exported:      time.Now().UTC(),
		Recipients:    recipients,
		Counts:        map[string]int{},
	}
	for _, shard := range shards {
		if err := ctx.Err(); err != nil {
			return Manifest{}, err
		}
		plaintext, rows, err := encodeJSONL(ctx, shard.Rows)
		if err != nil {
			return Manifest{}, fmt.Errorf("encode %s: %w", shard.Table, err)
		}
		if err := ctx.Err(); err != nil {
			return Manifest{}, err
		}
		entry, err := writeShard(ctx, cfg, old, shard.Table, shard.Path, plaintext, rows, reuseEncrypted, pool)
		if err != nil {
			return Manifest{}, err
		}
		recordShard(entry)
		if err := ctx.Err(); err != nil {
			return Manifest{}, err
		}
		countKey := strings.TrimSpace(shard.CountKey)
		if countKey == "" {
			countKey = shard.Table
		}
		manifest.Counts[countKey] += rows
	}
	filesManifest, fileIndex, err := writeFiles(ctx, cfg, old, files, reuseEncrypted, recordCreated)
	if err != nil {
		return Manifest{}, err
	}
	manifest.Files = filesManifest
	if len(fileIndex) > 0 {
		plaintext, rows, err := encodeJSONL(ctx, fileIndex)
		if err != nil {
			return Manifest{}, fmt.Errorf("encode backup file index: %w", err)
		}
		entry, err := writeShard(ctx, cfg, old, fileIndexTable, fileIndexPath, plaintext, rows, reuseEncrypted, pool)
		if err != nil {
			return Manifest{}, err
		}
		recordShard(entry)
	}
	for _, entry := range written {
		manifest.Shards = append(manifest.Shards, *entry)
	}
	sort.Slice(manifest.Shards, func(i, j int) bool { return manifest.Shards[i].Path < manifest.Shards[j].Path })
	if currentExists && equivalentPublishedManifest(current, manifest) {
		return current, nil
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	if err := writeManifest(ctx, cfg.Repo, manifest); err != nil {
		return Manifest{}, err
	}
	committed = true
	if err := removePreviousBackupFiles(ctx, cfg.Repo, current, manifest); err != nil {
		return manifest, fmt.Errorf("backup manifest committed; cleanup failed: %w", err)
	}
	return manifest, nil
}

func ReadSnapshot(cfg Config, manifest Manifest) ([]DecodedShard, error) {
	return readSnapshotProfile(cfg.CryptoProfile, manifest, func(shard ShardEntry) ([]byte, error) {
		return DecryptShardFile(cfg, shard)
	})
}

func readSnapshotProfile(profile CryptoProfile, manifest Manifest, load func(ShardEntry) ([]byte, error)) ([]DecodedShard, error) {
	if err := ValidateManifestProfile(profile, manifest); err != nil {
		return nil, err
	}
	var out []DecodedShard
	for _, shard := range manifest.Shards {
		if shard.Table == fileIndexTable {
			continue
		}
		plaintext, err := load(shard)
		if err != nil {
			return nil, err
		}
		if got := SHA256Hex(plaintext); got != shard.SHA256 {
			return nil, fmt.Errorf("backup shard hash mismatch for %s", shard.Path)
		}
		if profile == CryptoProfileHybrid {
			rows := 0
			for line := range bytes.SplitSeq(plaintext, []byte{'\n'}) {
				if len(bytes.TrimSpace(line)) != 0 {
					rows++
				}
			}
			if rows != shard.Rows {
				return nil, fmt.Errorf("backup shard row count mismatch for %s", shard.Path)
			}
		}
		out = append(out, DecodedShard{Entry: shard, Plaintext: plaintext})
	}
	return out, nil
}

func WriteShard(cfg Config, old Manifest, table, rel string, plaintext []byte, rows int, reuseEncrypted bool) (ShardEntry, error) {
	if !utf8.ValidString(table) {
		return ShardEntry{}, fmt.Errorf("backup table must be valid UTF-8")
	}
	if err := ValidateWriteProfile(cfg); err != nil {
		return ShardEntry{}, err
	}
	if err := validateArchiveRoot(cfg); err != nil {
		return ShardEntry{}, err
	}
	entry, err := writeShard(context.Background(), cfg, old, table, rel, plaintext, rows, reuseEncrypted, newShardReuse())
	if err != nil {
		return ShardEntry{}, err
	}
	return *entry, nil
}

func writeShard(ctx context.Context, cfg Config, old Manifest, table, rel string, plaintext []byte, rows int, reuseEncrypted bool, pool *shardReuse) (*ShardEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateWriteProfile(cfg); err != nil {
		return nil, err
	}
	if err := validatePriorProfile(cfg.CryptoProfile, old); err != nil {
		return nil, err
	}
	hash := SHA256Hex(plaintext)
	rel, err := cleanShardPath(rel)
	if err != nil {
		return nil, err
	}
	if reuseEncrypted {
		claim := &shardAssignment{request: shardRequest{table, rel, hash, int64(len(plaintext))}, entry: ShardEntry{Rows: rows}}
		found, err := pool.assign(ctx, cfg, old, claim, map[string]bool{})
		if err != nil {
			return nil, err
		}
		if found {
			return &claim.entry, nil
		}
	}
	var generation [16]byte
	if _, err := rand.Read(generation[:]); err != nil {
		return nil, err
	}
	targetRel := strings.TrimSuffix(versionedShardPath(rel, hash), ".age") + "-" + hex.EncodeToString(generation[:]) + ".age"
	target, err := ResolveShardPath(cfg.Repo, targetRel)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	encrypted, _, err := encryptShardProfile(ctx, plaintext, cfg.Recipients, cfg.CryptoProfile)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parent, leaf := filepath.Split(target)
	dir, err := makeArchiveDir(parent, 0o700)
	if err != nil {
		return nil, err
	}
	if err := writeNewShard(ctx, filepath.Join(dir, leaf), encrypted); err != nil {
		return nil, err
	}
	return &ShardEntry{Table: table, Path: targetRel, Rows: rows, SHA256: hash, Bytes: int64(len(encrypted))}, nil
}

func versionedShardPath(rel, hash string) string {
	prefix := strings.TrimSuffix(rel, ".age")
	if len(hash) > 12 {
		hash = hash[:12]
	}
	return prefix + "-" + hash + ".age"
}

func writeNewShard(ctx context.Context, target string, data []byte) error {
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		_ = file.Close()
		if !complete {
			_ = os.Remove(target)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(target)); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	complete = true
	return nil
}

func DecryptShardFile(cfg Config, shard ShardEntry) ([]byte, error) {
	target, err := ResolveShardPath(cfg.Repo, shard.Path)
	if err != nil {
		return nil, err
	}
	ciphertext, err := os.ReadFile(target) // #nosec G304 -- ResolveShardPath confines manifest-controlled paths below data/.
	if err != nil {
		return nil, err
	}
	return decryptManifestShard(cfg, shard, ciphertext)
}

func decryptManifestShard(cfg Config, shard ShardEntry, ciphertext []byte) ([]byte, error) {
	if cfg.CryptoProfile == CryptoProfileHybrid && int64(len(ciphertext)) != shard.Bytes {
		return nil, fmt.Errorf("backup shard size mismatch for %s", shard.Path)
	}
	return decryptShardProfile(ciphertext, cfg.Identity, cfg.CryptoProfile)
}

func ResolveShardPath(repo, rel string) (string, error) {
	clean, err := cleanShardPath(rel)
	if err != nil {
		return "", err
	}
	full := pathjoin.Under(repo, filepath.FromSlash(clean))
	root := filepath.Clean(filepath.Join(repo, "data"))
	parent := filepath.Clean(filepath.Dir(full))
	if parent != root && !strings.HasPrefix(parent, root+string(filepath.Separator)) {
		return "", fmt.Errorf("backup shard path escapes backup root: %s", rel)
	}
	return full, nil
}

func cleanShardPath(rel string) (string, error) {
	if !utf8.ValidString(rel) || strings.ContainsAny(rel, "\\\x00") {
		return "", fmt.Errorf("invalid backup shard path: %s", rel)
	}
	clean := path.Clean(strings.TrimSpace(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", fmt.Errorf("backup shard path escapes backup root: %s", rel)
	}
	if !strings.HasPrefix(clean, "data/") || !strings.HasSuffix(clean, ".age") {
		return "", fmt.Errorf("invalid backup shard path: %s", rel)
	}
	return clean, nil
}

func EncodeJSONL(rows any) ([]byte, int, error) {
	return encodeJSONL(context.Background(), rows)
}

func encodeJSONL(ctx context.Context, rows any) ([]byte, int, error) {
	value := reflect.ValueOf(rows)
	if value.Kind() != reflect.Slice {
		return nil, 0, fmt.Errorf("unsupported JSONL rows %T", rows)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i := 0; i < value.Len(); i++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		start := buf.Len()
		if err := enc.Encode(value.Index(i).Interface()); err != nil {
			return nil, 0, err
		}
		// Include the encoder's newline in the decoder scanner buffer limit.
		if buf.Len()-start > maxJSONLRowBytes {
			return nil, 0, fmt.Errorf("JSONL row exceeds %d bytes including newline", maxJSONLRowBytes)
		}
	}
	return buf.Bytes(), value.Len(), nil
}

func DecodeJSONL[T any](plaintext []byte, out *[]T) error {
	scanner := bufio.NewScanner(bytes.NewReader(plaintext))
	scanner.Buffer(make([]byte, 0, 64*1024), maxJSONLRowBytes)
	for scanner.Scan() {
		var value T
		if err := json.Unmarshal(scanner.Bytes(), &value); err != nil {
			return err
		}
		*out = append(*out, value)
	}
	return scanner.Err()
}

func ReadManifest(repo string) (Manifest, error) {
	file, err := os.OpenFile(pathjoin.Under(repo, "manifest.json"), os.O_RDONLY|manifestReadFlags, 0) // #nosec G304 -- repo is configured by caller.
	if err != nil {
		return Manifest{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Manifest{}, err
	}
	if !info.Mode().IsRegular() {
		return Manifest{}, fmt.Errorf("backup manifest is not a regular file: %s", file.Name())
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return Manifest{}, err
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, err
	}
	if manifest.Format != FormatVersion || manifest.CryptoProfile != CryptoProfileClassic {
		if err := validateManifestJSON(data); err != nil {
			return Manifest{}, err
		}
	}
	return manifest, nil
}

func WriteManifest(repo string, manifest Manifest) error {
	// This legacy helper has no selected profile or recovery identity. Hybrid
	// publication belongs to WriteSnapshotWithFiles and its locked preflight.
	if manifest.CryptoProfile != CryptoProfileClassic || manifest.Format == HybridFormatVersion {
		return fmt.Errorf("hybrid manifest publication requires WriteSnapshot")
	}
	repo, err := makeArchiveDir(repo, 0o755)
	if err != nil {
		return err
	}
	lock, err := filelock.Acquire(filepath.Join(repo, ".crawlkit-backup.lock"))
	if err != nil {
		return fmt.Errorf("lock backup writer: %w", err)
	}
	defer lock.Close()
	current, err := ReadManifest(repo)
	if err == nil {
		if current.CryptoProfile != CryptoProfileClassic || current.Format == HybridFormatVersion {
			return fmt.Errorf("backup format or crypto profile mismatch")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeManifest(context.Background(), repo, manifest)
}

func makeArchiveDir(dir string, mode os.FileMode) (string, error) {
	if err := os.MkdirAll(dir, mode); err != nil {
		return "", err
	}
	return pathjoin.ResolveDir(dir)
}

// encoding/json replaces malformed bytes with U+FFFD. Check identities
// before encoding so entries and map keys round-trip without collisions.
func (m Manifest) validText() bool {
	for _, r := range m.Recipients {
		if !utf8.ValidString(r) {
			return false
		}
	}
	for k := range m.Counts {
		if !utf8.ValidString(k) {
			return false
		}
	}
	for _, s := range m.Shards {
		if !utf8.ValidString(s.Table) || !utf8.ValidString(s.Path) || !utf8.ValidString(s.SHA256) {
			return false
		}
	}
	for _, f := range m.Files {
		if !utf8.ValidString(f.Shard) {
			return false
		}
	}
	return utf8.ValidString(string(m.CryptoProfile))
}

func writeManifest(ctx context.Context, repo string, manifest Manifest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if manifest.CryptoProfile != CryptoProfileClassic || manifest.Format == HybridFormatVersion {
		if err := ValidateManifestProfile(manifest.CryptoProfile, manifest); err != nil {
			return err
		}
	}
	if !manifest.validText() {
		return fmt.Errorf("backup manifest text must be valid UTF-8")
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(repo, 0o755); err != nil {
		return err
	}
	return writeFileAtomicContext(ctx, filepath.Join(repo, "manifest.json"), data, 0o600)
}

func writeFileAtomicContext(ctx context.Context, target string, data []byte, perm os.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(target)+".tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return err
	}
	_ = syncDir(dir)
	cleanup = false
	return nil
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	file, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}

func (m Manifest) Entry(path string) (ShardEntry, bool) {
	for _, shard := range m.Shards {
		if shard.Path == path {
			return shard, true
		}
	}
	return ShardEntry{}, false
}

// EquivalentManifest compares contents and counter keys, ignoring export times
// and encrypted object sizes.
func EquivalentManifest(a, b Manifest) bool {
	if a.Format != b.Format || a.CryptoProfile != b.CryptoProfile || a.Encrypted != b.Encrypted || !sameStrings(a.Recipients, b.Recipients) || !maps.Equal(a.Counts, b.Counts) || len(a.Shards) != len(b.Shards) || len(a.Files) != len(b.Files) {
		return false
	}
	for i := range a.Shards {
		left, right := a.Shards[i], b.Shards[i]
		left.Bytes, right.Bytes = 0, 0
		if left != right {
			return false
		}
	}
	for i := range a.Files {
		left, right := a.Files[i], b.Files[i]
		left.Bytes, right.Bytes = 0, 0
		if left != right {
			return false
		}
	}
	return true
}

// The classic public comparison intentionally ignores ciphertext sizes. The
// hybrid reader requires them, so publication must retain any repaired sizes.
func equivalentPublishedManifest(a, b Manifest) bool {
	if !EquivalentManifest(a, b) {
		return false
	}
	if b.CryptoProfile != CryptoProfileHybrid {
		return true
	}
	for i := range a.Shards {
		if a.Shards[i].Bytes != b.Shards[i].Bytes {
			return false
		}
	}
	for i := range a.Files {
		if a.Files[i].Bytes != b.Files[i].Bytes {
			return false
		}
	}
	return true
}

func RemoveStaleShards(repo string, shards []ShardEntry) error {
	return removeStaleShards(context.Background(), repo, shards)
}

func backupObjectPaths(repo string, manifest Manifest) (map[string]bool, error) {
	out := make(map[string]bool, len(manifest.Shards)+len(manifest.Files))
	for _, shard := range manifest.Shards {
		target, err := ResolveShardPath(repo, shard.Path)
		if err != nil {
			return nil, err
		}
		out[target] = true
	}
	for _, file := range manifest.Files {
		target, err := ResolveShardPath(repo, file.Shard)
		if err != nil {
			return nil, err
		}
		out[target] = true
	}
	return out, nil
}

func removePreviousBackupFiles(ctx context.Context, repo string, previous, current Manifest) error {
	keep, err := backupObjectPaths(repo, current)
	if err != nil {
		return err
	}
	prior, err := backupObjectPaths(repo, previous)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var candidates []string
	for target := range prior {
		if !keep[target] {
			candidates = append(candidates, target)
		}
	}
	stale, err := unretainedBackupPaths(ctx, repo, keep, candidates)
	if err != nil {
		return err
	}
	for _, target := range stale {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			continue
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func removeStaleShards(ctx context.Context, repo string, shards []ShardEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	repo, err := pathjoin.ResolveDir(repo)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	keep, err := backupObjectPaths(repo, Manifest{Shards: shards})
	if err != nil {
		return err
	}
	root := filepath.Join(repo, "data")
	if _, err := os.Stat(root); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	filesRoot := filepath.Join(root, "files")
	reserved, err := os.Stat(filesRoot)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if reserved != nil && reserved.IsDir() {
		inside, err := directoryHasAncestor(root, reserved)
		if err != nil || inside {
			return err
		}
		keep[filesRoot] = true
	}
	var stale []string
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			if reserved != nil {
				info, err := d.Info()
				if err != nil {
					return err
				}
				if os.SameFile(reserved, info) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if strings.HasSuffix(path, ".age") && !keep[path] {
			stale = append(stale, path)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(stale) == 0 {
		return nil
	}
	// The attachment subtree is unmanaged by record pruning. A published
	// attachment or its index may reach another entry through a directory link.
	current, err := ReadManifest(repo)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	attachments := Manifest{Files: current.Files}
	for _, entry := range current.Shards {
		if entry.Table == fileIndexTable {
			attachments.Shards = append(attachments.Shards, entry)
		}
	}
	paths, err := backupObjectPaths(repo, attachments)
	if err != nil {
		return err
	}
	maps.Copy(keep, paths)
	stale, err = unretainedBackupPaths(ctx, repo, keep, stale)
	if err != nil {
		return err
	}
	if len(stale) == 0 {
		return nil
	}
	if _, err := ReadManifest(repo); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, path := range stale {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("stale shard path escapes backup root: %s", path)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

func EncryptShard(plaintext []byte, recipients []string) ([]byte, string, error) {
	return encryptShardContext(context.Background(), plaintext, recipients)
}

func DecryptShard(ciphertext []byte, identityPath string) ([]byte, error) {
	return decryptShard(ciphertext, identityPath)
}

func SHA256Hex(data []byte) string {
	return sha256Hex(data)
}

func normalizedStrings(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func sameStrings(a, b []string) bool {
	return slices.Equal(normalizedStrings(a), normalizedStrings(b))
}

// ValidateManifestProfile checks the caller's explicit format/recipient contract.
// The public JSON manifest is not a signed or universally authenticated object.
func ValidateManifestProfile(profile CryptoProfile, manifest Manifest) error {
	format, err := FormatForProfile(profile)
	if err != nil {
		return err
	}
	if profile == CryptoProfileClassic && manifest.CryptoProfile == CryptoProfileClassic {
		if manifest.Format != FormatVersion {
			return fmt.Errorf("unsupported backup format %d", manifest.Format)
		}
		return nil
	}
	if manifest.Format != format || manifest.CryptoProfile != profile || !manifest.Encrypted {
		return fmt.Errorf("backup format or crypto profile mismatch")
	}
	if err := validateProfileRecipients(manifest.Recipients, profile); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, entry := range manifest.Shards {
		clean, err := cleanShardPath(entry.Path)
		digest, digestErr := hex.DecodeString(entry.SHA256)
		if err != nil || clean != entry.Path || seen[entry.Path] || digestErr != nil || len(digest) != 32 || hex.EncodeToString(digest) != entry.SHA256 || entry.Rows < 0 || entry.Bytes <= 0 {
			return fmt.Errorf("invalid backup shard metadata")
		}
		seen[entry.Path] = true
	}
	for _, entry := range manifest.Files {
		clean, err := cleanShardPath(entry.Shard)
		if err != nil || clean != entry.Shard || entry.Bytes <= 0 {
			return fmt.Errorf("invalid backup file metadata")
		}
	}
	for _, count := range manifest.Counts {
		if count < 0 {
			return fmt.Errorf("invalid backup count")
		}
	}
	return nil
}

func validatePriorProfile(profile CryptoProfile, manifest Manifest) error {
	// Legacy low-level writers also accept an incomplete format-0 prior manifest.
	if profile == CryptoProfileClassic && manifest.CryptoProfile == CryptoProfileClassic && (manifest.Format == 0 || manifest.Format == FormatVersion) {
		return nil
	}
	if manifest.Format == 0 && manifest.CryptoProfile == "" && !manifest.Encrypted && len(manifest.Recipients) == 0 && len(manifest.Shards) == 0 && len(manifest.Files) == 0 {
		return nil
	}
	return ValidateManifestProfile(profile, manifest)
}

// Reject ambiguous duplicate JSON keys before interpreting a public manifest.
func validateManifestJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var value func(int, bool) error
	value = func(depth int, foldKeys bool) error {
		if depth > 32 {
			return fmt.Errorf("backup manifest nesting exceeds limit")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		if delimiter, ok := token.(json.Delim); ok {
			if delimiter != '{' && delimiter != '[' {
				return fmt.Errorf("invalid backup manifest delimiter")
			}
			seen := map[string]bool{}
			for decoder.More() {
				childFoldKeys := true
				if delimiter == '{' {
					key, err := decoder.Token()
					if err != nil {
						return err
					}
					name, ok := key.(string)
					// Struct-field aliases are case-insensitive in encoding/json.
					// Count keys are application-owned, case-sensitive map keys.
					if depth == 0 && strings.EqualFold(name, "counts") {
						childFoldKeys = false
					}
					if foldKeys {
						name = strings.ToLower(name)
					}
					if !ok || seen[name] {
						return fmt.Errorf("duplicate backup manifest key")
					}
					seen[name] = true
				}
				if err := value(depth+1, childFoldKeys); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		}
		return nil
	}
	if err := value(0, true); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("backup manifest trailing data")
	}
	return nil
}
