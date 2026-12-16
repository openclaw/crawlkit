package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"filippo.io/age"
	"github.com/openclaw/crawlkit/internal/filelock"
	"github.com/openclaw/crawlkit/mirror"
)

const profileText = "profile backup record"
const profileMedia = "profile backup media\n"

func TestProfilePublicPreflight(t *testing.T) {
	for _, tc := range []struct {
		profile CryptoProfile
		format  int
	}{{CryptoProfileClassic, FormatVersion}, {CryptoProfileHybrid, HybridFormatVersion}} {
		got, err := FormatForProfile(tc.profile)
		if err != nil || got != tc.format {
			t.Fatalf("format for %q = %d, %v", tc.profile, got, err)
		}
	}
	if _, err := FormatForProfile("unknown"); err == nil {
		t.Fatal("unknown profile accepted")
	}
	// Classic recipient-only callers do not need a local recovery identity.
	profileOK(t, ValidateWriteProfile(Config{}))
	cfg := profileConfig(t, CryptoProfileHybrid)
	profileOK(t, ValidateWriteProfile(cfg))
	other := profileConfig(t, CryptoProfileHybrid)
	cfg.Identity = other.Identity
	profileFail(t, ValidateWriteProfile(cfg), "not an encryption recipient")
	if _, err := os.Stat(cfg.Repo); !os.IsNotExist(err) {
		t.Fatalf("preflight changed the destination: %v", err)
	}
}

func TestValidateWriteProfileNormalizesHybridRecipients(t *testing.T) {
	cfg := profileConfig(t, CryptoProfileHybrid)
	key := cfg.Recipients[0]
	cfg.Recipients = []string{"\u2003" + key + "\u0085", "", key}
	profileOK(t, ValidateWriteProfile(cfg))

	cfg.Identity = filepath.Join(t.TempDir(), "missing")
	cfg.Recipients = []string{"z-invalid", "  a-invalid  "}
	_, want := age.ParseHybridRecipient("a-invalid")
	if want == nil {
		t.Fatal("expected a-invalid to fail parsing")
	}
	err := ValidateWriteProfile(cfg)
	cause := errors.Unwrap(err)
	if cause == nil || cause.Error() != want.Error() {
		t.Fatalf("ValidateWriteProfile returned %v with cause %v, want cause %v", err, cause, want)
	}
}

func TestValidateManifestProfilePreservesFirstRecipientError(t *testing.T) {
	const first = "bad\xff"
	_, want := age.ParseHybridRecipient(first)
	if want == nil {
		t.Fatal("expected the first recipient to fail parsing")
	}
	manifest := Manifest{
		CryptoProfile: CryptoProfileHybrid,
		Format:        HybridFormatVersion,
		Encrypted:     true,
		Recipients:    []string{"", "\u2003" + first + "\u0085", "later"},
	}
	err := ValidateManifestProfile(CryptoProfileHybrid, manifest)
	cause := errors.Unwrap(err)
	if cause == nil || cause.Error() != want.Error() {
		t.Fatalf("ValidateManifestProfile returned %v with cause %v, want cause %v", err, cause, want)
	}
}

func profileOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func profileWrite(t *testing.T, name string, body []byte) {
	t.Helper()
	profileOK(t, os.MkdirAll(filepath.Dir(name), 0o700))
	profileOK(t, os.WriteFile(name, body, 0o600))
}

func profileRead(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	profileOK(t, err)
	return b
}

func profileConfig(t *testing.T, profile CryptoProfile) Config {
	t.Helper()
	root := t.TempDir()
	key := filepath.Join(root, "identity.txt")
	recipient, err := EnsureIdentityProfile(key, profile)
	profileOK(t, err)
	return Config{CryptoProfile: profile, Repo: filepath.Join(root, "repo"), Identity: key, Recipients: []string{recipient}}
}

func profileShards() []Shard {
	return []Shard{{Table: "messages", Path: "data/messages.jsonl.gz.age", Rows: []row{{ID: "1", Body: profileText}}}}
}

func profileSnapshot(t *testing.T, cfg Config) Manifest {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source.txt")
	profileWrite(t, source, []byte(profileMedia))
	m, err := WriteSnapshotWithFiles(t.Context(), cfg, profileShards(), []File{{Path: "media/file.txt", Source: source}}, Manifest{})
	profileOK(t, err)
	return m
}

func profileRecovered(t *testing.T, cfg Config, m Manifest, target string) {
	t.Helper()
	shards, err := ReadSnapshot(cfg, m)
	profileOK(t, err)
	if len(shards) != 1 {
		t.Fatalf("decoded shards = %d", len(shards))
	}
	var rows []row
	profileOK(t, DecodeJSONL(shards[0].Plaintext, &rows))
	if !reflect.DeepEqual(rows, []row{{ID: "1", Body: profileText}}) {
		t.Fatalf("recovered rows = %+v", rows)
	}
	n, err := RestoreFilesUnder(t.Context(), cfg, m, target, "media")
	profileOK(t, err)
	if n != 1 || string(profileRead(t, filepath.Join(target, "media/file.txt"))) != profileMedia {
		t.Fatal("media recovery differs")
	}
}

func profileClone(t *testing.T, m Manifest) Manifest {
	t.Helper()
	b, err := json.Marshal(m)
	profileOK(t, err)
	var out Manifest
	profileOK(t, json.Unmarshal(b, &out))
	return out
}

func profileFail(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), contains) {
		t.Fatalf("error = %v, want %q", err, contains)
	}
}

// This is a real additional age stanza, not a mocked decoder. It protects the
// existing classic reader's acceptance of headers with an unrelated recipient.
type profileExtraRecipient struct{ postQuantum bool }

func (r profileExtraRecipient) Wrap([]byte) ([]*age.Stanza, error) {
	return []*age.Stanza{{Type: "unrelated", Body: []byte("recipient")}}, nil
}

func (r profileExtraRecipient) WrapWithLabels(key []byte) ([]*age.Stanza, []string, error) {
	stanzas, err := r.Wrap(key)
	if r.postQuantum {
		return stanzas, []string{"postquantum"}, err
	}
	return stanzas, nil, err
}

func profileAge(t *testing.T, plaintext []byte, recipients ...age.Recipient) []byte {
	t.Helper()
	var compressed, encrypted bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, err := gz.Write(plaintext)
	profileOK(t, err)
	profileOK(t, gz.Close())
	w, err := age.Encrypt(&encrypted, recipients...)
	profileOK(t, err)
	_, err = w.Write(compressed.Bytes())
	profileOK(t, err)
	profileOK(t, w.Close())
	return encrypted.Bytes()
}

func TestProfileClassicCompatibility(t *testing.T) {
	cfg := profileConfig(t, CryptoProfileClassic)
	m := profileSnapshot(t, cfg)
	if FormatVersion != 1 || m.Format != 1 || m.CryptoProfile != "" {
		t.Fatal("classic default changed")
	}
	b, err := json.Marshal(cfg)
	profileOK(t, err)
	if bytes.Contains(b, []byte("crypto_profile")) {
		t.Fatal("zero selector became serialized policy")
	}
	// The old reader required format 1 and payload digests, not the later
	// hybrid-only recipient, count, encrypted-size, or row-count metadata.
	legacy := profileClone(t, m)
	legacy.Encrypted = false
	legacy.Recipients = nil
	legacy.Counts = map[string]int{"messages": -1}
	for i := range legacy.Shards {
		legacy.Shards[i].Bytes = 0
		legacy.Shards[i].Rows = 99
	}
	for i := range legacy.Files {
		legacy.Files[i].Bytes = 0
	}
	profileRecovered(t, cfg, legacy, t.TempDir())
	writer := cfg
	writer.Identity = ""
	next, err := WriteSnapshot(t.Context(), writer, profileShards(), m)
	profileOK(t, err)
	if _, err := ReadSnapshot(cfg, next); err != nil {
		t.Fatal(err)
	}
	recipient, err := age.ParseX25519Recipient(cfg.Recipients[0])
	profileOK(t, err)
	plain := []byte("{\"id\":\"legacy\"}\n")
	ciphertext := profileAge(t, plain, recipient, profileExtraRecipient{})
	got, err := DecryptShard(ciphertext, cfg.Identity)
	profileOK(t, err)
	if !bytes.Equal(got, plain) {
		t.Fatal("classic helper rejected an unrelated age stanza")
	}
	profileWrite(t, filepath.Join(cfg.Repo, "data/legacy.age"), ciphertext)
	_, err = ReadSnapshot(cfg, Manifest{Format: 1, Shards: []ShardEntry{{Table: "legacy", Path: "data/legacy.age", SHA256: SHA256Hex(plain)}}})
	profileOK(t, err)
	profileWrite(t, filepath.Join(cfg.Repo, "manifest.json"), []byte(`{"format":0,"format":1,"encrypted":false,"shards":[]}`))
	_, err = ReadManifest(cfg.Repo)
	profileOK(t, err)
}

func TestProfileHybridRoundTrip(t *testing.T) {
	cfg := profileConfig(t, CryptoProfileHybrid)
	m := profileSnapshot(t, cfg)
	if m.Format != 2 || m.CryptoProfile != "age-mlkem768x25519-v1" || !m.Encrypted {
		t.Fatal("public hybrid format differs")
	}
	encoded, err := json.Marshal(cfg)
	profileOK(t, err)
	var decoded Config
	profileOK(t, json.Unmarshal(encoded, &decoded))
	if decoded.CryptoProfile != CryptoProfileHybrid {
		t.Fatal("serialized opt-in was lost")
	}
	for _, entry := range m.Shards {
		ciphertext := profileRead(t, filepath.Join(cfg.Repo, filepath.FromSlash(entry.Path)))
		profileOK(t, ValidateCiphertextProfile(CryptoProfileHybrid, bytes.NewReader(ciphertext)))
		if bytes.Contains(ciphertext, []byte(profileText)) {
			t.Fatal("plaintext in encrypted object")
		}
	}
	profileRecovered(t, cfg, m, t.TempDir())
	// A refresh of the same records must authenticate reused objects.
	before := publishedFiles(t, cfg.Repo)
	source := filepath.Join(t.TempDir(), "source.txt")
	profileWrite(t, source, []byte(profileMedia))
	again, err := WriteSnapshotWithFiles(t.Context(), cfg, profileShards(), []File{{Path: "media/file.txt", Source: source}}, m)
	profileOK(t, err)
	if !EquivalentManifest(m, again) || !m.Exported.Equal(again.Exported) || !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Fatal("unchanged hybrid snapshot was republished")
	}
}

func TestProfileHybridRefusal(t *testing.T) {
	good := profileConfig(t, CryptoProfileHybrid)
	other := profileConfig(t, CryptoProfileHybrid)
	classic := profileConfig(t, CryptoProfileClassic)
	for _, tc := range []struct {
		name, want string
		change     func(*Config)
	}{
		{"unknown", "unsupported backup crypto profile", func(c *Config) { c.CryptoProfile = "unknown" }},
		{"missing key", "hybrid backup identity required", func(c *Config) { c.Identity = "" }},
		{"wrong key type", "parse hybrid age identity", func(c *Config) { c.Identity = classic.Identity }},
		{"unmatched recovery", "not an encryption recipient", func(c *Config) { c.Identity = other.Identity }},
		{"mixed recipients", "parse hybrid age recipient", func(c *Config) { c.Recipients = append(c.Recipients, classic.Recipients[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := good
			cfg.Recipients = append([]string(nil), good.Recipients...)
			cfg.Repo = filepath.Join(t.TempDir(), "not-created")
			tc.change(&cfg)
			_, err := WriteSnapshot(t.Context(), cfg, profileShards(), Manifest{})
			profileFail(t, err, tc.want)
			if _, err := os.Stat(cfg.Repo); !os.IsNotExist(err) {
				t.Fatalf("failed preflight mutated destination: %v", err)
			}
		})
	}
	m := profileSnapshot(t, good)
	for _, tc := range []struct {
		name string
		edit func(*Manifest)
	}{
		{"format", func(m *Manifest) { m.Format = 1 }},
		{"profile", func(m *Manifest) { m.CryptoProfile = "" }},
		{"recipients", func(m *Manifest) { m.Recipients = classic.Recipients }},
		{"duplicate recipients", func(m *Manifest) { m.Recipients = append(m.Recipients, m.Recipients[0]) }},
		{"size", func(m *Manifest) { m.Shards[0].Bytes = 0 }},
		{"digest", func(m *Manifest) { m.Shards[0].SHA256 = "bad" }},
		{"rows", func(m *Manifest) { m.Shards[0].Rows = -1 }},
		{"path", func(m *Manifest) { m.Shards[0].Path = "../escape" }},
		{"file size", func(m *Manifest) { m.Files[0].Bytes = 0 }},
		{"count", func(m *Manifest) { m.Counts["messages"] = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := profileClone(t, m)
			tc.edit(&bad)
			if _, err := ReadSnapshot(good, bad); err == nil {
				t.Fatal("malformed hybrid manifest accepted")
			}
		})
	}
	bad := profileClone(t, m)
	for i := range bad.Shards {
		if bad.Shards[i].Table == "messages" {
			bad.Shards[i].Rows++
		}
	}
	_, err := ReadSnapshot(good, bad)
	profileFail(t, err, "row count mismatch")
	pq, err := age.ParseHybridRecipient(good.Recipients[0])
	profileOK(t, err)
	ciphertext := profileAge(t, []byte("mixed header"), pq, profileExtraRecipient{postQuantum: true})
	_, err = decryptShardProfile(ciphertext, good.Identity, CryptoProfileHybrid)
	profileFail(t, err, "stanza disagrees")
	data, err := json.Marshal(m)
	profileOK(t, err)
	data = bytes.Replace(data, []byte(`"format":2`), []byte(`"format":1,"format":2`), 1)
	profileWrite(t, filepath.Join(good.Repo, "manifest.json"), data)
	_, err = ReadManifest(good.Repo)
	profileFail(t, err, "duplicate backup manifest key")
}

func TestProfilePublicationFailure(t *testing.T) {
	fresh := profileConfig(t, CryptoProfileHybrid)
	firstFailure := append(profileShards(), Shard{Table: "later", Path: "data/later.age", Rows: make(chan int)})
	_, err := WriteSnapshot(t.Context(), fresh, firstFailure, Manifest{})
	profileFail(t, err, "encode later")
	if _, err := os.Stat(filepath.Join(fresh.Repo, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("failed first publication created a manifest: %v", err)
	}
	// Cleanup may retain empty directories, but retry must not need destructive
	// manual cleanup or silently admit an unpublished encrypted object.
	_, err = WriteSnapshot(t.Context(), fresh, profileShards(), Manifest{})
	profileOK(t, err)
	cfg := profileConfig(t, CryptoProfileHybrid)
	m := profileSnapshot(t, cfg)
	before := publishedFiles(t, cfg.Repo)
	broken := append(profileShards(), Shard{Table: "later", Path: "data/later.age", Rows: make(chan int)})
	_, err = WriteSnapshot(t.Context(), cfg, broken, m)
	profileFail(t, err, "encode later")
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Fatal("failed publication changed existing objects")
	}
	lock, err := filelock.Acquire(filepath.Join(cfg.Repo, ".crawlkit-backup.lock"))
	profileOK(t, err)
	_, err = WriteSnapshot(t.Context(), cfg, profileShards(), m)
	profileFail(t, err, "lock backup writer")
	profileOK(t, lock.Close())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = WriteSnapshot(ctx, cfg, profileShards(), m)
	if err != context.Canceled {
		t.Fatalf("cancellation = %v", err)
	}
	classic := profileConfig(t, CryptoProfileClassic)
	cm := profileSnapshot(t, classic)
	cb := publishedFiles(t, classic.Repo)
	wrongRoot := cfg
	wrongRoot.Repo = classic.Repo
	_, err = WriteSnapshot(t.Context(), wrongRoot, profileShards(), Manifest{})
	profileFail(t, err, "profile mismatch")
	if !reflect.DeepEqual(cb, publishedFiles(t, classic.Repo)) {
		t.Fatal("hybrid write changed classic root")
	}
	wrongRoot = classic
	wrongRoot.Repo = cfg.Repo
	_, err = WriteSnapshot(t.Context(), wrongRoot, profileShards(), cm)
	profileFail(t, err, "profile mismatch")
	if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
		t.Fatal("classic write changed hybrid root")
	}
	wrongRoot = cfg
	wrongRoot.Repo = t.TempDir()
	profileWrite(t, filepath.Join(wrongRoot.Repo, "data/retained.age"), []byte("retained"))
	_, err = WriteSnapshot(t.Context(), wrongRoot, profileShards(), Manifest{})
	profileFail(t, err, "new archive root")
	// Media authentication must fail before replacing this target file.
	filePath := filepath.Join(cfg.Repo, filepath.FromSlash(m.Files[0].Shard))
	body := profileRead(t, filePath)
	body[len(body)-1] ^= 1
	profileWrite(t, filePath, body)
	target := t.TempDir()
	profileWrite(t, filepath.Join(target, "media/file.txt"), []byte("previous"))
	_, err = RestoreFiles(t.Context(), cfg, m, target)
	if err == nil || string(profileRead(t, filepath.Join(target, "media/file.txt"))) != "previous" {
		t.Fatal("failed media verification replaced destination")
	}
}

func TestProfileLegacyManifestPublication(t *testing.T) {
	classic := profileConfig(t, CryptoProfileClassic)
	cm := profileSnapshot(t, classic)
	hybrid := profileConfig(t, CryptoProfileHybrid)
	hm := profileSnapshot(t, hybrid)
	classicBefore := publishedFiles(t, classic.Repo)
	hybridBefore := publishedFiles(t, hybrid.Repo)
	profileFail(t, WriteManifest(classic.Repo, hm), "requires WriteSnapshot")
	profileFail(t, WriteManifest(hybrid.Repo, cm), "profile mismatch")
	fresh := filepath.Join(t.TempDir(), "not-created")
	profileFail(t, WriteManifest(fresh, hm), "requires WriteSnapshot")
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Fatalf("legacy hybrid publication created a root: %v", err)
	}
	if !reflect.DeepEqual(classicBefore, publishedFiles(t, classic.Repo)) || !reflect.DeepEqual(hybridBefore, publishedFiles(t, hybrid.Repo)) {
		t.Fatal("legacy helper changed a cross-profile archive")
	}
	lock, err := filelock.Acquire(filepath.Join(classic.Repo, ".crawlkit-backup.lock"))
	profileOK(t, err)
	profileFail(t, WriteManifest(classic.Repo, cm), "lock backup writer")
	profileOK(t, lock.Close())
	profileOK(t, WriteManifest(classic.Repo, cm))
	profileRecovered(t, classic, cm, t.TempDir())
	profileRecovered(t, hybrid, hm, t.TempDir())
	// The old helper's incomplete classic metadata remains representable.
	legacyRoot := filepath.Join(t.TempDir(), "legacy")
	profileOK(t, WriteManifest(legacyRoot, Manifest{}))
	profileOK(t, WriteManifest(legacyRoot, Manifest{Format: FormatVersion}))
}

func TestProfileHybridRefreshRepairsCiphertextSizes(t *testing.T) {
	for _, object := range []string{"record", "media"} {
		t.Run(object, func(t *testing.T) {
			cfg := profileConfig(t, CryptoProfileHybrid)
			first := profileSnapshot(t, cfg)
			bad := profileClone(t, first)
			if object == "record" {
				for i := range bad.Shards {
					if bad.Shards[i].Table == "messages" {
						bad.Shards[i].Bytes++
					}
				}
				_, err := ReadSnapshot(cfg, bad)
				profileFail(t, err, "size mismatch")
			} else {
				bad.Files[0].Bytes++
				target := t.TempDir()
				profileWrite(t, filepath.Join(target, "media/file.txt"), []byte("previous"))
				_, err := RestoreFilesUnder(t.Context(), cfg, bad, target, "media")
				if err == nil || string(profileRead(t, filepath.Join(target, "media/file.txt"))) != "previous" {
					t.Fatal("wrong ciphertext size replaced a restored file")
				}
			}
			if !EquivalentManifest(first, bad) {
				t.Fatal("public size-insensitive equivalence changed")
			}
			encoded, err := json.Marshal(bad)
			profileOK(t, err)
			profileWrite(t, filepath.Join(cfg.Repo, "manifest.json"), encoded)
			before := publishedFiles(t, cfg.Repo)
			delete(before, "manifest.json")
			source := filepath.Join(t.TempDir(), "source.txt")
			profileWrite(t, source, []byte(profileMedia))
			next, err := WriteSnapshotWithFiles(t.Context(), cfg, profileShards(), []File{{Path: "media/file.txt", Source: source}}, bad)
			profileOK(t, err)
			stored, err := ReadManifest(cfg.Repo)
			profileOK(t, err)
			if !reflect.DeepEqual(next.Shards, first.Shards) || !reflect.DeepEqual(next.Files, first.Files) || !reflect.DeepEqual(stored, next) {
				t.Fatal("refresh did not publish repaired ciphertext sizes")
			}
			after := publishedFiles(t, cfg.Repo)
			delete(after, "manifest.json")
			if !reflect.DeepEqual(before, after) {
				t.Fatal("size-only repair rewrote authenticated objects")
			}
			profileRecovered(t, cfg, stored, t.TempDir())
		})
	}
}

func profileGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	argv := append([]string{"-c", "user.name=Backup Tests", "-c", "user.email=backup-tests@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + t.TempDir()}, args...)
	cmd := exec.CommandContext(t.Context(), "git", argv...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v: %v: %s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

func TestProfileHybridRequiresNewGitRoot(t *testing.T) {
	t.Run("Git template branches directory", func(t *testing.T) {
		for _, kind := range []string{"empty", "nonempty", "file", "symlink"} {
			t.Run(kind, func(t *testing.T) {
				cfg := profileConfig(t, CryptoProfileHybrid)
				profileOK(t, os.MkdirAll(cfg.Repo, 0o700))
				profileGit(t, cfg.Repo, "init", "--initial-branch=main")
				branches := filepath.Join(cfg.Repo, ".git", "branches")
				profileOK(t, os.RemoveAll(branches))
				switch kind {
				case "empty", "nonempty":
					profileOK(t, os.Mkdir(branches, 0o700))
					if kind == "nonempty" {
						profileOK(t, os.WriteFile(filepath.Join(branches, "retained"), []byte("history"), 0o600))
					}
				case "file":
					profileOK(t, os.WriteFile(branches, []byte("history"), 0o600))
				case "symlink":
					if err := os.Symlink(t.TempDir(), branches); err != nil {
						if runtime.GOOS == "windows" {
							t.Skipf("symlink unavailable: %v", err)
						}
						profileOK(t, err)
					}
				}
				if kind == "empty" {
					m := profileSnapshot(t, cfg)
					profileRecovered(t, cfg, m, t.TempDir())
					return
				}
				var before map[string][]byte
				var linkBefore string
				if kind == "symlink" {
					var err error
					linkBefore, err = os.Readlink(branches)
					profileOK(t, err)
				} else {
					before = publishedFiles(t, cfg.Repo)
				}
				_, err := WriteSnapshot(t.Context(), cfg, profileShards(), Manifest{})
				profileFail(t, err, "new archive root")
				if kind == "symlink" {
					linkAfter, err := os.Readlink(branches)
					profileOK(t, err)
					if linkAfter != linkBefore {
						t.Fatal("Git metadata refusal changed the symlink")
					}
				} else if !reflect.DeepEqual(before, publishedFiles(t, cfg.Repo)) {
					t.Fatal("Git metadata refusal changed the archive")
				}
				if _, err := os.Stat(filepath.Join(cfg.Repo, "manifest.json")); !os.IsNotExist(err) {
					t.Fatalf("Git metadata refusal published a manifest: %v", err)
				}
			})
		}
	})
	t.Run("new repository and failed first publication", func(t *testing.T) {
		cfg := profileConfig(t, CryptoProfileHybrid)
		profileOK(t, os.MkdirAll(cfg.Repo, 0o700))
		profileGit(t, cfg.Repo, "init", "--initial-branch=main")
		broken := append(profileShards(), Shard{Table: "later", Path: "data/later.age", Rows: make(chan int)})
		_, err := WriteSnapshot(t.Context(), cfg, broken, Manifest{})
		profileFail(t, err, "encode later")
		if _, err := os.Stat(filepath.Join(cfg.Repo, "manifest.json")); !os.IsNotExist(err) {
			t.Fatalf("failed initial snapshot published a manifest: %v", err)
		}
		m := profileSnapshot(t, cfg)
		profileRecovered(t, cfg, m, t.TempDir())
	})
	t.Run("retained classic history", func(t *testing.T) {
		classic := profileConfig(t, CryptoProfileClassic)
		cm := profileSnapshot(t, classic)
		profileGit(t, classic.Repo, "init", "--initial-branch=main")
		profileGit(t, classic.Repo, "add", "--", "manifest.json", "data")
		profileGit(t, classic.Repo, "commit", "-m", "classic recovery")
		ref := profileGit(t, classic.Repo, "rev-parse", "HEAD")
		profileOK(t, os.Remove(filepath.Join(classic.Repo, "manifest.json")))
		profileOK(t, os.RemoveAll(filepath.Join(classic.Repo, "data")))
		hybrid := profileConfig(t, CryptoProfileHybrid)
		hybrid.Repo = classic.Repo
		before := publishedFiles(t, classic.Repo)
		_, err := WriteSnapshot(t.Context(), hybrid, profileShards(), Manifest{})
		profileFail(t, err, "new archive root")
		if !reflect.DeepEqual(before, publishedFiles(t, classic.Repo)) || profileGit(t, classic.Repo, "rev-parse", "HEAD") != ref {
			t.Fatal("hybrid refusal changed retained classic history")
		}
		opts := mirror.Options{RepoPath: classic.Repo}
		hm, gotRef, err := ReadManifestAt(t.Context(), opts, ref)
		profileOK(t, err)
		if gotRef != ref || !EquivalentManifest(cm, hm) {
			t.Fatal("retained classic manifest changed")
		}
		decoded, _, err := ReadSnapshotAt(t.Context(), classic, opts, hm, ref)
		profileOK(t, err)
		if len(decoded) != 1 || !bytes.Contains(decoded[0].Plaintext, []byte(profileText)) {
			t.Fatal("retained classic records did not recover")
		}
		target := t.TempDir()
		n, _, err := RestoreFilesAtUnder(t.Context(), classic, opts, hm, ref, target, "media")
		profileOK(t, err)
		if n != 1 || string(profileRead(t, filepath.Join(target, "media/file.txt"))) != profileMedia {
			t.Fatal("retained classic media did not recover")
		}
		// Even when the branch and reflog disappear, real dangling Git objects
		// still identify this as retained history rather than a fresh init.
		profileGit(t, classic.Repo, "update-ref", "-d", "refs/heads/main")
		for _, name := range []string{"logs", "index", "COMMIT_EDITMSG"} {
			profileOK(t, os.RemoveAll(filepath.Join(classic.Repo, ".git", name)))
		}
		before = publishedFiles(t, classic.Repo)
		_, err = WriteSnapshot(t.Context(), hybrid, profileShards(), Manifest{})
		profileFail(t, err, "retained objects or references")
		if !reflect.DeepEqual(before, publishedFiles(t, classic.Repo)) {
			t.Fatal("hybrid refusal changed dangling classic objects")
		}
	})
}

func TestProfileRetainedRecovery(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := profileConfig(t, profile)
			profileOK(t, os.MkdirAll(cfg.Repo, 0o700))
			profileGit(t, cfg.Repo, "init", "--initial-branch=main")
			m := profileSnapshot(t, cfg)
			profileGit(t, cfg.Repo, "add", "--", "manifest.json", "data")
			profileGit(t, cfg.Repo, "commit", "-m", "retained backup")
			ref := profileGit(t, cfg.Repo, "rev-parse", "HEAD")
			profileRecovered(t, cfg, m, t.TempDir())
			opts := mirror.Options{RepoPath: cfg.Repo}
			hm, mr, err := ReadManifestAt(t.Context(), opts, ref)
			profileOK(t, err)
			decoded, sr, err := ReadSnapshotAt(t.Context(), cfg, opts, hm, ref)
			profileOK(t, err)
			if mr != ref || sr != ref || len(decoded) != 1 || !bytes.Contains(decoded[0].Plaintext, []byte(profileText)) {
				t.Fatal("historical record recovery differs")
			}
			target := t.TempDir()
			n, fr, err := RestoreFilesAtUnder(t.Context(), cfg, opts, hm, ref, target, "media")
			profileOK(t, err)
			if n != 1 || fr != ref || string(profileRead(t, filepath.Join(target, "media/file.txt"))) != profileMedia {
				t.Fatal("historical media recovery differs")
			}
		})
	}
}

func TestProfileLegacyReaderRefusal(t *testing.T) {
	reader := os.Getenv("PQC_C159_LEGACY_READER")
	if reader == "" {
		t.Skip("requires separately built and pinned canonical legacy reader")
	}
	for _, profile := range []CryptoProfile{CryptoProfileHybrid, CryptoProfileClassic} {
		cfg := profileConfig(t, profile)
		profileSnapshot(t, cfg)
		expect := "classic"
		if profile == CryptoProfileHybrid {
			expect = "unsupported"
		}
		args := []string{"--archive", cfg.Repo, "--identity", cfg.Identity, "--expect", expect, "--destination", t.TempDir(), "--contains", profileText, "--media", "media/file.txt", "--media-content", profileMedia}
		cmd := exec.CommandContext(t.Context(), reader, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("genuine legacy reader %s: %v: %s", expect, err, out)
		}
		var result struct {
			Status string `json:"status"`
		}
		profileOK(t, json.Unmarshal(out, &result))
		if result.Status != expect {
			t.Fatalf("legacy reader status = %q", result.Status)
		}
	}
}

func TestEnsureHybridIdentityConcurrentCreatorsAgree(t *testing.T) {
	name := filepath.Join(t.TempDir(), "keys", "identity.txt")
	const count = 8
	start := make(chan struct{})
	results := make([]string, count)
	errs := make([]error, count)
	var workers sync.WaitGroup
	for i := range count {
		workers.Go(func() { <-start; results[i], errs[i] = EnsureIdentityProfile(name, CryptoProfileHybrid) })
	}
	close(start)
	workers.Wait()
	want, err := RecipientFromIdentityProfile(name, CryptoProfileHybrid)
	profileOK(t, err)
	for i := range count {
		if errs[i] != nil || results[i] != want {
			t.Fatalf("concurrent identity %d failed: %v", i, errs[i])
		}
	}
	before := profileRead(t, name)
	_, err = EnsureIdentity(name)
	if err == nil || !bytes.Equal(before, profileRead(t, name)) {
		t.Fatal("classic helper replaced hybrid identity")
	}
	entries, err := os.ReadDir(filepath.Dir(name))
	profileOK(t, err)
	if len(entries) != 1 {
		t.Fatal("identity staging files leaked")
	}
	info, err := os.Stat(name)
	profileOK(t, err)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatal("identity permissions are not private")
	}
	cfg := Config{CryptoProfile: CryptoProfileHybrid, Repo: filepath.Join(t.TempDir(), "repo"), Identity: name, Recipients: []string{want}}
	manifest := profileSnapshot(t, cfg)
	profileRecovered(t, cfg, manifest, t.TempDir())
}

var _ age.RecipientWithLabels = profileExtraRecipient{}

func TestSnapshotRefreshUsesCurrentRecordMetadata(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		for _, change := range []string{"row count", "renamed legacy table"} {
			t.Run(string(profile)+"/"+change, func(t *testing.T) {
				cfg := profileConfig(t, profile)
				shards := profileShards()
				prior, err := WriteSnapshot(t.Context(), cfg, shards, Manifest{})
				profileOK(t, err)
				switch change {
				case "row count":
					prior.Shards[0].Rows++
				case "renamed legacy table":
					// Early archives stored the shard at its logical path.
					stored, err := ResolveShardPath(cfg.Repo, prior.Shards[0].Path)
					profileOK(t, err)
					legacy, err := ResolveShardPath(cfg.Repo, shards[0].Path)
					profileOK(t, err)
					profileOK(t, os.Rename(stored, legacy))
					prior.Shards[0].Path = shards[0].Path
					shards[0].Table = "renamed"
				}
				raw, err := json.Marshal(prior)
				profileOK(t, err)
				profileWrite(t, filepath.Join(cfg.Repo, "manifest.json"), raw)
				next, err := WriteSnapshot(t.Context(), cfg, shards, prior)
				profileOK(t, err)
				stored, err := ReadManifest(cfg.Repo)
				profileOK(t, err)
				if !reflect.DeepEqual(stored.Shards, next.Shards) || !reflect.DeepEqual(stored.Counts, next.Counts) || len(next.Shards) != 1 {
					t.Fatal("published manifest differs from returned shard metadata")
				}
				entry := next.Shards[0]
				if entry.Table != shards[0].Table || entry.Rows != 1 || entry.Path != prior.Shards[0].Path {
					t.Fatalf("refresh retained stale metadata or replaced the verified object: %+v", entry)
				}
				decoded, err := ReadSnapshot(cfg, stored)
				profileOK(t, err)
				if len(decoded) != 1 || decoded[0].Entry != entry {
					t.Fatal("restored record differs from the refreshed manifest")
				}
			})
		}
	}
}
