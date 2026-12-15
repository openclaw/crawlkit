package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"filippo.io/age"
	"github.com/openclaw/crawlkit/internal/pathjoin"
	"golang.org/x/text/unicode/norm"
)

type File struct {
	Path   string
	Source string
	info   os.FileInfo
}

const (
	fileIndexTable = "_backup_files"
	fileIndexPath  = "data/files/index.jsonl.gz.age"
)

type fileIndexRecord struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type indexedFile struct {
	Entry  FileEntry
	Record fileIndexRecord
}

type encryptedFileLoader func(string) (io.ReadCloser, error)

func CollectFiles(ctx context.Context, root, prefix string) ([]File, error) {
	if err := validateWindowsPathSpelling(root); err != nil {
		return nil, err
	}
	if root == "" || root == "." {
		return nil, fmt.Errorf("file root is required")
	}
	prefix = strings.Trim(strings.TrimSpace(filepath.ToSlash(prefix)), "/")
	if prefix != "" {
		if _, err := cleanFilePath(prefix); err != nil {
			return nil, err
		}
	}
	root, err := fileTreeRoot(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if root == "." {
		return nil, fmt.Errorf("file root is required")
	}
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var files []File
	err = filepath.WalkDir(root, func(source string, entry os.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, source)
		if err != nil {
			return err
		}
		logical := filepath.ToSlash(rel)
		if prefix != "" {
			logical = path.Join(prefix, logical)
		}
		logical, err = cleanFilePath(logical)
		if err != nil {
			return err
		}
		files = append(files, File{Path: logical, Source: source, info: info})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// Resolve the parent components before walking or deriving child names.
// Preserve the last entry so the caller can inspect a terminal symlink.
func fileTreeRoot(root string) (string, error) {
	if !pathjoin.HasPOSIXParent(root) {
		return filepath.Clean(root), nil
	}
	// A trailing slash or dot requires a directory. Preserve lookup errors
	// before stripping either, and still permit creation of a missing leaf.
	if _, err := os.Stat(root); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	root = strings.TrimRight(root, "/")
	for strings.HasSuffix(root, "/.") {
		root = strings.TrimRight(strings.TrimSuffix(root, "/."), "/")
	}
	dir, leaf := filepath.Split(root)
	if leaf == ".." {
		return pathjoin.ResolveDir(root)
	}
	parent, err := pathjoin.ResolveDir(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, leaf), nil
}

func writeFiles(ctx context.Context, cfg Config, old Manifest, files []File, reuseEncrypted bool, recordCreated func(string)) ([]FileEntry, []fileIndexRecord, error) {
	ordered := append([]File(nil), files...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	oldByHash := make(map[string]indexedFile, len(old.Files))
	if reuseEncrypted && len(files) > 0 {
		records, err := loadLocalFileIndex(cfg, old)
		if err == nil {
			for index, entry := range old.Files {
				record := records[index]
				oldByHash[record.SHA256] = indexedFile{Entry: entry, Record: record}
			}
		}
	}
	written := make(map[string]FileEntry, len(files))
	seenPaths := make(map[string]struct{}, len(files))
	out := make([]FileEntry, 0, len(files))
	index := make([]fileIndexRecord, 0, len(files))
	for _, file := range ordered {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		logical, err := cleanFilePath(file.Path)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := seenPaths[logical]; exists {
			return nil, nil, fmt.Errorf("duplicate backup file path: %s", logical)
		}
		seenPaths[logical] = struct{}{}
		hashValue, size, sourceInfo, err := hashFile(ctx, file)
		if err != nil {
			return nil, nil, err
		}
		if entry, ok, err := reusableFileEntry(ctx, cfg, oldByHash, written, hashValue, size); err != nil {
			return nil, nil, err
		} else if ok {
			out = append(out, entry)
			index = append(index, fileIndexRecord{Path: logical, SHA256: hashValue, Size: size})
			continue
		}
		tmpPath, hashValue, size, encryptedSize, err := encryptFileTempProfile(ctx, file, sourceInfo, cfg.Repo, cfg.Recipients, cfg.CryptoProfile)
		if err != nil {
			return nil, nil, err
		}
		keepTemp := true
		defer func() {
			if keepTemp {
				_ = os.Remove(tmpPath)
			}
		}()
		if entry, ok, err := reusableFileEntry(ctx, cfg, oldByHash, written, hashValue, size); err != nil {
			return nil, nil, err
		} else if ok {
			if err := os.Remove(tmpPath); err != nil {
				return nil, nil, err
			}
			keepTemp = false
			out = append(out, entry)
			index = append(index, fileIndexRecord{Path: logical, SHA256: hashValue, Size: size})
			continue
		}
		shard, err := randomFileShard(cfg.Repo)
		if err != nil {
			return nil, nil, err
		}
		target, err := ResolveShardPath(cfg.Repo, shard)
		if err != nil {
			return nil, nil, err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return nil, nil, err
		}
		if err := os.Rename(tmpPath, target); err != nil {
			return nil, nil, err
		}
		keepTemp = false
		recordCreated(shard)
		if err := syncDir(filepath.Dir(target)); err != nil {
			return nil, nil, err
		}
		entry := FileEntry{Shard: shard, Bytes: encryptedSize}
		written[hashValue] = entry
		out = append(out, entry)
		index = append(index, fileIndexRecord{Path: logical, SHA256: hashValue, Size: size})
	}
	return out, index, nil
}

func reusableFileEntry(ctx context.Context, cfg Config, oldByHash map[string]indexedFile, written map[string]FileEntry, hashValue string, size int64) (FileEntry, bool, error) {
	if entry, ok := written[hashValue]; ok {
		return entry, true, nil
	}
	oldFile, ok := oldByHash[hashValue]
	if !ok || oldFile.Record.Size != size {
		return FileEntry{}, false, nil
	}
	target, err := ResolveShardPath(cfg.Repo, oldFile.Entry.Shard)
	if err != nil {
		return FileEntry{}, false, err
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return FileEntry{}, false, nil
		}
		return FileEntry{}, false, err
	}
	if !info.Mode().IsRegular() || !verifiedStoredPayload(ctx, cfg, target, hashValue, size) {
		return FileEntry{}, false, nil
	}
	entry := FileEntry{Shard: oldFile.Entry.Shard, Bytes: info.Size()}
	written[hashValue] = entry
	return entry, true, nil
}

func loadLocalFileIndex(cfg Config, manifest Manifest) ([]fileIndexRecord, error) {
	if err := ValidateManifestProfile(cfg.CryptoProfile, manifest); err != nil {
		return nil, err
	}
	if len(manifest.Files) == 0 {
		return nil, nil
	}
	_, identityData, err := readConfiguredIdentity(cfg.Identity)
	if err != nil {
		return nil, err
	}
	identity, _, err := parseProfileIdentity(identityData, cfg.CryptoProfile)
	if err != nil {
		return nil, err
	}
	return readFileIndex(identity, manifest, func(rel string) (io.ReadCloser, error) {
		shard, err := ResolveShardPath(cfg.Repo, rel)
		if err != nil {
			return nil, err
		}
		return os.Open(shard) // #nosec G304 -- ResolveShardPath confines manifest-controlled paths below data/.
	})
}

func randomFileShard(repo string) (string, error) {
	for range 10 {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return "", err
		}
		rel := path.Join("data/files/objects", hex.EncodeToString(id[:])+".gz.age")
		target, err := ResolveShardPath(repo, rel)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(target); os.IsNotExist(err) {
			return rel, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("generate unique backup file object path")
}

func RestoreFiles(ctx context.Context, cfg Config, manifest Manifest, targetRoot string) (int, error) {
	return RestoreFilesUnder(ctx, cfg, manifest, targetRoot, "")
}

// RestoreFilesUnder requires every file to be under requiredPrefix, if nonempty.
// Shard paths and prefix membership are validated before any payload is restored.
func RestoreFilesUnder(ctx context.Context, cfg Config, manifest Manifest, targetRoot, requiredPrefix string) (int, error) {
	return restoreFilesProfile(ctx, cfg.CryptoProfile, cfg.Identity, manifest, targetRoot, requiredPrefix, func(rel string) (io.ReadCloser, error) {
		shard, err := ResolveShardPath(cfg.Repo, rel)
		if err != nil {
			return nil, err
		}
		return os.Open(shard) // #nosec G304 -- ResolveShardPath confines manifest-controlled paths below data/.
	})
}

func restoreFilesProfile(ctx context.Context, profile CryptoProfile, identityPath string, manifest Manifest, targetRoot, requiredPrefix string, load encryptedFileLoader) (int, error) {
	if err := ValidateManifestProfile(profile, manifest); err != nil {
		return 0, err
	}
	_, identityData, err := readConfiguredIdentity(identityPath)
	if err != nil {
		return 0, err
	}
	identity, _, err := parseProfileIdentity(identityData, profile)
	if err != nil {
		return 0, err
	}
	records, err := readFileIndex(identity, manifest, load)
	if err != nil {
		return 0, err
	}
	seen := make(map[string]struct{}, len(manifest.Files))
	prefix := ""
	if requiredPrefix != "" {
		prefix, err = cleanFilePath(requiredPrefix)
		if err != nil {
			return 0, err
		}
	}
	for index, entry := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		record := records[index]
		logical := record.Path
		logical, err = cleanFilePath(logical)
		if err != nil {
			return 0, err
		}
		if prefix != "" && logical != prefix && !strings.HasPrefix(logical, prefix+"/") {
			return 0, fmt.Errorf("backup file path is outside required prefix %s: %s", prefix, logical)
		}
		if _, exists := seen[logical]; exists {
			return 0, fmt.Errorf("duplicate backup file path: %s", logical)
		}
		seen[logical] = struct{}{}
		if _, err := ResolveShardPath(".", entry.Shard); err != nil {
			return 0, err
		}
	}
	destination := newRestoreDirectory(targetRoot)
	published := 0
	for index, entry := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return published, err
		}
		record := records[index]
		ciphertext, err := load(entry.Shard)
		if err != nil {
			return published, err
		}
		replaced, err := restoreFile(ctx, identity, ciphertextForIdentity(identity, ciphertext, entry.Bytes), destination, record.Path, record)
		closeErr := ciphertext.Close()
		if replaced {
			published++
		}
		if err != nil {
			return published, err
		}
		if closeErr != nil {
			return published, closeErr
		}
	}
	return published, nil
}

func readFileIndex(identity age.Identity, manifest Manifest, load encryptedFileLoader) ([]fileIndexRecord, error) {
	if len(manifest.Files) == 0 {
		return []fileIndexRecord{}, nil
	}
	var indexEntry *ShardEntry
	for index := range manifest.Shards {
		if manifest.Shards[index].Table != fileIndexTable {
			continue
		}
		if indexEntry != nil {
			return nil, fmt.Errorf("backup contains multiple file indexes")
		}
		indexEntry = &manifest.Shards[index]
	}
	if indexEntry == nil {
		return nil, fmt.Errorf("backup file index is missing")
	}
	ciphertext, err := load(indexEntry.Path)
	if err != nil {
		return nil, err
	}
	plaintext, decryptErr := decryptFilePayload(identity, ciphertextForIdentity(identity, ciphertext, indexEntry.Bytes))
	closeErr := ciphertext.Close()
	if decryptErr != nil {
		return nil, decryptErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if SHA256Hex(plaintext) != indexEntry.SHA256 {
		return nil, fmt.Errorf("backup file index hash mismatch")
	}
	var records []fileIndexRecord
	if err := DecodeJSONL(plaintext, &records); err != nil {
		return nil, fmt.Errorf("decode backup file index: %w", err)
	}
	if (strictHybridIdentity(identity) && len(records) != indexEntry.Rows) || len(records) != len(manifest.Files) {
		return nil, fmt.Errorf("backup file index count mismatch")
	}
	seen := make(map[string]struct{}, len(records))
	for index := range records {
		record := &records[index]
		logical, err := cleanFilePath(record.Path)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[logical]; exists {
			return nil, fmt.Errorf("duplicate backup file index path: %s", logical)
		}
		seen[logical] = struct{}{}
		record.Path = logical
		if record.Size < 0 {
			return nil, fmt.Errorf("invalid backup file size for %s", logical)
		}
		hashBytes, err := hex.DecodeString(record.SHA256)
		if err != nil || len(hashBytes) != sha256.Size {
			return nil, fmt.Errorf("invalid backup file hash for %s", logical)
		}
	}
	return records, nil
}

func decryptFilePayload(identity age.Identity, ciphertext io.Reader) ([]byte, error) {
	decrypted, err := age.Decrypt(ciphertext, identity)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(decrypted)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	plaintext, err := io.ReadAll(gz)
	if err != nil {
		return nil, err
	}
	if strictHybridIdentity(identity) {
		if _, err := io.Copy(io.Discard, decrypted); err != nil {
			return nil, err
		}
	}
	return plaintext, nil
}

func restoreFile(ctx context.Context, identity age.Identity, ciphertext io.Reader, destination *restoreDirectory, logical string, record fileIndexRecord) (bool, error) {
	decrypted, err := age.Decrypt(ciphertext, identity)
	if err != nil {
		return false, err
	}
	gz, err := gzip.NewReader(decrypted)
	if err != nil {
		return false, err
	}
	defer gz.Close()
	target, err := destination.target(logical)
	if err != nil {
		return false, err
	}
	// Keep the stage short even when the destination occupies a full name.
	// Use a different leading dot count so the stage cannot be the destination.
	pattern := "..r-"
	if strings.HasPrefix(filepath.Base(target), "..") {
		pattern = ".r-"
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), pattern)
	if err != nil {
		return false, err
	}
	tmpPath := tmp.Name()
	destination.changed(filepath.Dir(target), filepath.Base(tmpPath), "")
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return false, err
	}
	hasher := sha256.New()
	size, err := copyContext(ctx, io.MultiWriter(tmp, hasher), io.LimitReader(gz, record.Size))
	if err == nil && size == record.Size {
		// Verify EOF without writing beyond the declared size or overflowing it.
		var extra int64
		extra, err = copyContext(ctx, io.Discard, io.LimitReader(gz, 1))
		if err == nil && extra != 0 {
			err = fmt.Errorf("backup file exceeds declared size for %s", logical)
		}
	}
	if err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := gz.Close(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if strictHybridIdentity(identity) {
		if _, err := copyContext(ctx, io.Discard, decrypted); err != nil {
			_ = tmp.Close()
			return false, err
		}
	}
	if size != record.Size || hex.EncodeToString(hasher.Sum(nil)) != record.SHA256 {
		_ = tmp.Close()
		return false, fmt.Errorf("backup file verification failed for %s", logical)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	// The directory can change while the payload is being verified.
	if _, err := destination.target(logical); err != nil {
		return false, err
	}
	// os.Rename replaces regular files, including via MoveFileEx with
	// MOVEFILE_REPLACE_EXISTING on Windows, without first hiding the old file.
	if err := os.Rename(tmpPath, target); err != nil {
		return false, err
	}
	destination.claim(filepath.Dir(target), filepath.Base(target))
	destination.changed(filepath.Dir(target), filepath.Base(target), filepath.Base(tmpPath))
	return true, syncDir(filepath.Dir(target))
}

func encryptFileTempProfile(ctx context.Context, source File, expected os.FileInfo, repo string, recipientStrings []string, profile CryptoProfile) (string, string, int64, int64, error) {
	recipients, err := parseProfileRecipients(recipientStrings, profile)
	if err != nil {
		return "", "", 0, 0, err
	}
	tmpDir := filepath.Join(repo, "data", "files")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", "", 0, 0, err
	}
	in, _, err := openSourceFile(source, expected)
	if err != nil {
		return "", "", 0, 0, err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(tmpDir, ".file.tmp-")
	if err != nil {
		return "", "", 0, 0, err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", "", 0, 0, err
	}
	encrypted, err := age.Encrypt(tmp, recipients...)
	if err != nil {
		_ = tmp.Close()
		return "", "", 0, 0, err
	}
	gz := gzip.NewWriter(encrypted)
	gz.ModTime = time.Unix(0, 0).UTC()
	hasher := sha256.New()
	size, err := copyContext(ctx, gz, io.TeeReader(in, hasher))
	if err != nil {
		_ = gz.Close()
		_ = encrypted.Close()
		_ = tmp.Close()
		return "", "", 0, 0, err
	}
	if err := gz.Close(); err != nil {
		_ = encrypted.Close()
		_ = tmp.Close()
		return "", "", 0, 0, err
	}
	if err := encrypted.Close(); err != nil {
		_ = tmp.Close()
		return "", "", 0, 0, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", "", 0, 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", "", 0, 0, err
	}
	info, err := os.Stat(tmpPath)
	if err != nil {
		return "", "", 0, 0, err
	}
	cleanup = false
	return tmpPath, hex.EncodeToString(hasher.Sum(nil)), size, info.Size(), nil
}

func hashFile(ctx context.Context, source File) (string, int64, os.FileInfo, error) {
	file, info, err := openSourceFile(source, source.info)
	if err != nil {
		return "", 0, nil, err
	}
	defer file.Close()
	hasher := sha256.New()
	size, err := copyContext(ctx, hasher, file)
	if err != nil {
		return "", 0, nil, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, info, nil
}

func openSourceFile(source File, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	before, err := os.Lstat(source.Source)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("backup file is not regular: %s", source.Source)
	}
	if expected != nil && !os.SameFile(expected, before) {
		return nil, nil, fmt.Errorf("backup file changed during collection: %s", source.Source)
	}
	file, err := os.Open(source.Source) // #nosec G304 -- identity checks bind the opened file to the collected regular file before reads.
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) || (expected != nil && !os.SameFile(expected, after)) {
		_ = file.Close()
		return nil, nil, fmt.Errorf("backup file changed before open: %s", source.Source)
	}
	return file, after, nil
}

// A destination may resolve several logical names to one directory entry.
// Check the actual names on this volume, including parent components.
type restoreDirectory struct {
	root   string
	names  map[string]directoryListing
	claims map[string][]string
}

type directoryListing struct {
	complete bool
	info     os.FileInfo
	names    map[string]bool
}

func newRestoreDirectory(root string) *restoreDirectory {
	return &restoreDirectory{root: root, names: make(map[string]directoryListing), claims: make(map[string][]string)}
}

func (d *restoreDirectory) checkName(parent, name string) error {
	dir, err := os.Stat(parent)
	if err != nil {
		return err
	}
	listing, ok := d.names[parent]
	if ok && (!os.SameFile(listing.info, dir) || !listing.info.ModTime().Equal(dir.ModTime())) {
		delete(d.names, parent)
		listing = directoryListing{}
	}
	path := filepath.Join(parent, name)
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// Some filesystems store a different Unicode normalization than the
	// requested name. A listing alone can then authorize the second spelling.
	for _, previous := range d.claims[filepath.Join(parent, norm.NFD.String(name))] {
		if previous == name {
			continue
		}
		other, err := os.Lstat(filepath.Join(parent, previous))
		if err != nil {
			return err
		}
		if os.SameFile(info, other) {
			return fmt.Errorf("restore name %q aliases previously restored %q", name, previous)
		}
	}
	// Windows can retain a directory timestamp across a case-only rename.
	// Ask for the selected entry's current spelling before trusting any listing.
	if runtime.GOOS == "windows" {
		stored, err := storedLeaf(backupEntry{path, info}, d.root)
		// A Windows listing here contains only entries this restore created.
		// Permit their exact names if the parent denies enumeration and its
		// identity and timestamp still match the recorded creation.
		if errors.Is(err, os.ErrPermission) && listing.names[name] {
			return nil
		}
		if err != nil {
			return err
		}
		if stored != name {
			return fmt.Errorf("restore path aliases a different directory entry: %s", path)
		}
		return nil
	}
	if !listing.names[name] && !listing.complete {
		entries, err := os.ReadDir(parent)
		if errors.Is(err, os.ErrPermission) {
			// Some volumes expose the selected entry's name without a listing.
			if stored, ok := pathjoin.StoredEntryName(path); ok {
				if stored != name {
					return fmt.Errorf("restore path aliases a different directory entry: %s", path)
				}
				return nil
			}
		}
		if err != nil {
			return err
		}
		listing = directoryListing{info: dir, complete: true, names: make(map[string]bool, len(entries))}
		for _, entry := range entries {
			listing.names[entry.Name()] = true
		}
		d.names[parent] = listing
	}
	if !listing.names[name] {
		return fmt.Errorf("restore path aliases a different directory entry: %s", path)
	}
	return nil
}

func (d *restoreDirectory) claim(parent, name string) {
	key := filepath.Join(parent, norm.NFD.String(name))
	if !slices.Contains(d.claims[key], name) {
		d.claims[key] = append(d.claims[key], name)
	}
}

// Account for a directory change made immediately after checking its names.
// Keep exact names we created even in a directory we cannot enumerate.
func (d *restoreDirectory) changed(parent, added, removed string) {
	info, err := os.Stat(parent)
	if err != nil {
		delete(d.names, parent)
		return
	}
	listing := d.names[parent]
	if listing.names == nil {
		listing.names = make(map[string]bool)
	}
	listing.info = info
	delete(listing.names, removed)
	listing.names[added] = true
	d.names[parent] = listing
}

func (d *restoreDirectory) target(logical string) (string, error) {
	logical, err := cleanFilePath(logical)
	if err != nil {
		return "", err
	}
	// A logical archive name must map to a local name without changing identity.
	// Localize also rejects Windows device names and alternate data streams.
	if _, err := filepath.Localize(logical); err != nil {
		return "", fmt.Errorf("invalid restore destination %q: %w", logical, err)
	}
	if err := validateWindowsPathSpelling(logical); err != nil {
		return "", err
	}
	if err := validateWindowsPathSpelling(d.root); err != nil {
		return "", err
	}
	root, err := fileTreeRoot(d.root)
	if err != nil {
		return "", err
	}
	if root == "." {
		return "", fmt.Errorf("restore root is required")
	}
	if _, err := ensureDirectory(root); err != nil {
		return "", err
	}
	parts := strings.Split(logical, "/")
	parent := root
	for _, part := range parts[:len(parts)-1] {
		if err := d.checkName(parent, part); err != nil {
			return "", err
		}
		child := filepath.Join(parent, part)
		created, err := ensureDirectory(child)
		if err != nil {
			return "", err
		}
		if created {
			d.changed(parent, part, "")
		}
		d.claim(parent, part)
		parent = child
	}
	name := parts[len(parts)-1]
	if err := d.checkName(parent, name); err != nil {
		return "", err
	}
	target := filepath.Join(parent, name)
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", fmt.Errorf("restore target is not a regular file: %s", logical)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return target, nil
}

func validateWindowsPathSpelling(name string) error {
	if runtime.GOOS == "windows" {
		for _, component := range strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' }) {
			if component != "." && component != ".." && (strings.HasSuffix(component, " ") || strings.HasSuffix(component, ".")) {
				return fmt.Errorf("backup path has ambiguous trailing spaces or dots on Windows: %q", component)
			}
		}
	}
	return nil
}

func ensureDirectory(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		err := os.Mkdir(dir, 0o700)
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("restore path is not a directory: %s", dir)
	}
	return false, nil
}

func cleanFilePath(value string) (string, error) {
	if value == "" || !utf8.ValidString(value) || strings.ContainsAny(value, "\\\x00") {
		return "", fmt.Errorf("invalid backup file path: %q", value)
	}
	clean := path.Clean(value)
	local := filepath.FromSlash(clean)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) || filepath.IsAbs(local) || filepath.VolumeName(local) != "" {
		return "", fmt.Errorf("backup file path escapes restore root: %s", value)
	}
	return clean, nil
}

func copyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buffer := make([]byte, 256*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		read, readErr := src.Read(buffer)
		if read > 0 {
			written, writeErr := dst.Write(buffer[:read])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != read {
				return total, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			return total, nil
		}
		if readErr != nil {
			return total, readErr
		}
	}
}

func readEncryptedFileBytes(data []byte) io.ReadCloser {
	return io.NopCloser(bytes.NewReader(data))
}

// ciphertextSizeReader makes a declared encrypted size part of the streaming
// EOF check. It does not buffer payloads or publish a partial restored file.
type ciphertextSizeReader struct {
	source    io.Reader
	remaining int64
}

func (r *ciphertextSizeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining < 0 {
		return 0, fmt.Errorf("invalid encrypted file size")
	}
	if r.remaining == 0 {
		var extra [1]byte
		n, err := r.source.Read(extra[:])
		if n != 0 {
			return 0, fmt.Errorf("encrypted file exceeds declared size")
		}
		return 0, err
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.source.Read(p)
	r.remaining -= int64(n)
	if err == io.EOF && r.remaining != 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}
