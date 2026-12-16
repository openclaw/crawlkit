package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"
	"github.com/openclaw/crawlkit/internal/pathjoin"
)

func identityLocations(p string) (selected, previous string) {
	after, expanded := strings.CutPrefix(p, "~/")
	if !expanded && p != "~" {
		return p, p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p, p
	}
	if p == "~" {
		return home, home
	}
	previous = filepath.Join(home, after)
	if pathjoin.HasPOSIXParent(home) || pathjoin.HasPOSIXParent(after) {
		return strings.TrimRight(home, "/") + "/" + after, previous
	}
	return previous, previous
}

// Older home expansion cleaned parent components before opening the identity.
// If that spelling selected a different key, require an explicit migration.
func readConfiguredIdentity(configured string) (string, []byte, error) {
	path, previous := identityLocations(configured)
	data, err := os.ReadFile(path) // #nosec G304 -- configured local age identity.
	if !os.IsNotExist(err) || previous == path {
		return path, data, err
	}
	info, statErr := os.Stat(previous)
	if os.IsNotExist(statErr) {
		return path, nil, err
	}
	if statErr != nil {
		return path, nil, statErr
	}
	if !info.Mode().IsRegular() {
		return path, nil, err
	}
	// A concurrent creator may have published the selected identity during Stat.
	if data, err := os.ReadFile(path); !os.IsNotExist(err) { // #nosec G304 -- configured local age identity.
		return path, data, err
	}
	return path, nil, fmt.Errorf("backup identity exists at the previous location %q; configure that explicit path to keep the original recipient", previous)
}

func EnsureIdentity(path string) (string, error) {
	path, data, err := readConfiguredIdentity(path)
	if err == nil {
		identity, err := parseIdentity(data)
		if err != nil {
			return "", err
		}
		return identity.Recipient().String(), nil
	} else if !os.IsNotExist(err) {
		return "", err
	}

	identity, err := age.GenerateX25519Identity()
	if err != nil {
		return "", err
	}
	return publishIdentity(path, identity.String(), identity.Recipient().String(), CryptoProfileClassic)
}

func bindIdentityParent(parent string) (string, error) {
	if filepath.Separator != '/' || filepath.IsAbs(parent) {
		return parent, nil
	}
	// A symlink named by PWD may change without changing the process cwd.
	cwd, err := syscall.Getwd()
	if err != nil {
		return "", err
	}
	// A removed working directory can leave Getwd reporting its former name.
	// Never let MkdirAll recreate it or install a key in its replacement.
	current, err := os.Stat(".")
	if err != nil {
		return "", err
	}
	named, err := os.Stat(cwd)
	if os.IsNotExist(err) {
		return "", syscall.ENOENT
	}
	if err != nil {
		return "", err
	}
	if !os.SameFile(current, named) {
		return "", syscall.ENOENT
	}
	return strings.TrimSuffix(cwd, "/") + "/" + parent, nil
}

func prepareIdentityTarget(path string) (string, error) {
	parent, leaf := filepath.Split(path)
	if leaf == "" || leaf == "." || leaf == ".." {
		return "", fmt.Errorf("identity path requires a filename: %q", path)
	}
	if filepath.Separator != '/' || parent == "" {
		parent = filepath.Dir(path)
	}
	parent, err := bindIdentityParent(parent)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	if filepath.Separator == '/' {
		// Check the literal traversal before EvalSymlinks can simplify "..".
		if _, err := os.Stat(parent); err != nil {
			return "", err
		}
		var err error
		parent, err = filepath.EvalSymlinks(parent)
		if err != nil {
			return "", err
		}
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, leaf), nil
}

func publishIdentity(path, secret, recipient string, profile CryptoProfile) (string, error) {
	path, err := prepareIdentityTarget(path)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".identity-")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return "", err
	}
	if _, err := file.WriteString(secret + "\n"); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	// Publish a complete key without replacing a concurrent creator's identity.
	if err := os.Link(file.Name(), path); err != nil {
		if os.IsExist(err) {
			return RecipientFromIdentityProfile(path, profile)
		}
		return "", err
	}
	if err := syncDir(dir); err != nil {
		return "", err
	}
	return recipient, nil
}

func RecipientFromIdentity(path string) (string, error) {
	_, data, err := readConfiguredIdentity(path)
	if err != nil {
		return "", err
	}
	identity, err := parseIdentity(data)
	if err != nil {
		return "", err
	}
	return identity.Recipient().String(), nil
}

func encryptShardContext(ctx context.Context, plaintext []byte, recipientStrings []string) ([]byte, string, error) {
	return encryptShardProfile(ctx, plaintext, recipientStrings, CryptoProfileClassic)
}

func encryptShardProfile(ctx context.Context, plaintext []byte, recipientStrings []string, profile CryptoProfile) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	recipients, err := parseProfileRecipients(recipientStrings, profile)
	if err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	gz.ModTime = time.Unix(0, 0).UTC()
	_, _ = gz.Write(plaintext)
	_ = gz.Close()
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}

	var encrypted bytes.Buffer
	w, err := age.Encrypt(&encrypted, recipients...)
	if err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	_, _ = w.Write(compressed.Bytes())
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return encrypted.Bytes(), sha256Hex(plaintext), nil
}

func decryptShard(ciphertext []byte, identityPath string) ([]byte, error) {
	return decryptShardProfile(ciphertext, identityPath, CryptoProfileClassic)
}

func decryptShardProfile(ciphertext []byte, identityPath string, profile CryptoProfile) ([]byte, error) {
	_, data, err := readConfiguredIdentity(identityPath)
	if err != nil {
		return nil, err
	}
	identity, _, err := parseProfileIdentity(data, profile)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(ciphertext), identity)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()
	plaintext, err := io.ReadAll(gz)
	if err != nil {
		return nil, err
	}
	if _, err := drainHybridPayload(profile, r); err != nil {
		return nil, err
	}
	return plaintext, nil
}

// Reuse requires authenticated plaintext matching the current source. A missing
// identity or damaged object falls back to fresh encryption from that source.
func verifiedStoredPayload(ctx context.Context, cfg Config, target, hash string, size int64) bool {
	if size < 0 || ctx.Err() != nil {
		return false
	}
	_, data, err := readConfiguredIdentity(cfg.Identity)
	if err != nil {
		return false
	}
	identity, _, err := parseProfileIdentity(data, cfg.CryptoProfile)
	if err != nil {
		return false
	}
	file, err := os.Open(target) // #nosec G304 -- callers resolve stored paths with ResolveShardPath.
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	decrypted, err := age.Decrypt(file, identity)
	if err != nil {
		return false
	}
	gz, err := gzip.NewReader(decrypted)
	if err != nil {
		return false
	}
	defer gz.Close()
	hasher := sha256.New()
	n, err := copyContext(ctx, hasher, io.LimitReader(gz, size))
	if err != nil || n != size {
		return false
	}
	// Probe EOF separately to avoid size+1 overflow and check the gzip/age tail.
	extra, err := copyContext(ctx, io.Discard, io.LimitReader(gz, 1))
	if err != nil || extra != 0 {
		return false
	}
	if cfg.CryptoProfile == CryptoProfileClassic {
		return ctx.Err() == nil && hex.EncodeToString(hasher.Sum(nil)) == hash
	}
	_, err = copyContext(ctx, io.Discard, decrypted)
	return err == nil && ctx.Err() == nil && hex.EncodeToString(hasher.Sum(nil)) == hash
}

func parseRecipients(values []string) ([]age.Recipient, error) {
	var out []age.Recipient
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		recipient, err := age.ParseX25519Recipient(value)
		if err != nil {
			return nil, fmt.Errorf("parse age recipient: %w", err)
		}
		out = append(out, recipient)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one age recipient is required")
	}
	return out, nil
}

func parseIdentity(data []byte) (*age.X25519Identity, error) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		identity, err := age.ParseX25519Identity(line)
		if err != nil {
			return nil, fmt.Errorf("parse age identity: %w", err)
		}
		return identity, nil
	}
	return nil, fmt.Errorf("age identity file is empty")
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
