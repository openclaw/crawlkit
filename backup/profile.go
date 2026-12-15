package backup

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/openclaw/crawlkit/internal/pathjoin"
)

// CryptoProfile selects a backup format explicitly. Its zero value preserves
// the classic format and never enables hybrid encryption implicitly.
type CryptoProfile string

const (
	CryptoProfileClassic CryptoProfile = ""
	CryptoProfileHybrid  CryptoProfile = "age-mlkem768x25519-v1"
	// HybridFormatVersion is intentionally unreadable by classic format-1 readers.
	HybridFormatVersion = 2
)

// FormatForProfile returns the stored format for an explicit profile.
func FormatForProfile(profile CryptoProfile) (int, error) {
	switch profile {
	case CryptoProfileClassic:
		return FormatVersion, nil
	case CryptoProfileHybrid:
		return HybridFormatVersion, nil
	}
	return 0, fmt.Errorf("unsupported backup crypto profile %q", profile)
}

func profileStanza(profile CryptoProfile) (string, error) {
	if _, err := FormatForProfile(profile); err != nil {
		return "", err
	}
	if profile == CryptoProfileHybrid {
		return "mlkem768x25519", nil
	}
	return "X25519", nil
}

func parseProfileRecipients(values []string, profile CryptoProfile) ([]age.Recipient, error) {
	if _, err := FormatForProfile(profile); err != nil {
		return nil, err
	}
	if profile == CryptoProfileClassic {
		return parseRecipients(values)
	}
	return parseHybridRecipients(values)
}

type profileIdentity struct {
	identity age.Identity
	stanza   string
}

func (i profileIdentity) Unwrap(stanzas []*age.Stanza) ([]byte, error) {
	if len(stanzas) == 0 {
		return nil, fmt.Errorf("backup age header has no recipients")
	}
	for _, stanza := range stanzas {
		if stanza == nil || stanza.Type != i.stanza {
			return nil, fmt.Errorf("backup age stanza disagrees with crypto profile")
		}
	}
	return i.identity.Unwrap(stanzas)
}

func parseProfileIdentity(data []byte, profile CryptoProfile) (age.Identity, string, error) {
	stanza, err := profileStanza(profile)
	if err != nil {
		return nil, "", err
	}
	if profile == CryptoProfileClassic {
		identity, err := parseIdentity(data)
		if err != nil {
			return nil, "", err
		}
		return identity, identity.Recipient().String(), nil
	}
	identity, recipient, err := parseHybridIdentity(data)
	if err != nil {
		return nil, "", err
	}
	return profileIdentity{identity, stanza}, recipient, nil
}

// RecipientFromIdentityProfile derives a recipient without changing the identity.
func RecipientFromIdentityProfile(path string, profile CryptoProfile) (string, error) {
	if profile == CryptoProfileClassic {
		return RecipientFromIdentity(path)
	}
	if _, err := FormatForProfile(profile); err != nil {
		return "", err
	}
	data, err := os.ReadFile(expandHome(path))
	if err != nil {
		return "", err
	}
	_, recipient, err := parseProfileIdentity(data, profile)
	return recipient, err
}

// EnsureIdentityProfile creates a private identity without replacing an existing file.
func EnsureIdentityProfile(path string, profile CryptoProfile) (string, error) {
	if profile == CryptoProfileClassic {
		return EnsureIdentity(path)
	}
	path = expandHome(path)
	if _, err := FormatForProfile(profile); err != nil {
		return "", err
	}
	if data, err := os.ReadFile(path); err == nil {
		_, recipient, err := parseProfileIdentity(data, profile)
		return recipient, err
	} else if !os.IsNotExist(err) {
		return "", err
	}
	secret, recipient, err := generateHybridIdentity()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".identity-")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.WriteString(secret + "\n"); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := os.Link(file.Name(), path); err != nil {
		if os.IsExist(err) {
			return RecipientFromIdentityProfile(path, profile)
		}
		return "", err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return "", err
	}
	return recipient, nil
}

// ValidateCiphertextProfile checks a bounded, structurally valid age header.
// It does not authenticate the public manifest or prove payload integrity.
func ValidateCiphertextProfile(profile CryptoProfile, src io.Reader) error {
	expected, err := profileStanza(profile)
	if err != nil {
		return err
	}
	header, err := age.ExtractHeader(io.LimitReader(src, 1<<20))
	if err != nil {
		return err
	}
	count := 0
	for _, line := range strings.Split(string(header), "\n") {
		if !strings.HasPrefix(line, "-> ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != expected {
			return fmt.Errorf("backup age stanza disagrees with crypto profile")
		}
		count++
	}
	if count == 0 {
		return fmt.Errorf("backup age header has no recipients")
	}
	return nil
}

func validateProfileRecipients(values []string, profile CryptoProfile) error {
	recipients, err := parseProfileRecipients(values, profile)
	if err != nil {
		return err
	}
	if len(recipients) != len(values) {
		return fmt.Errorf("noncanonical backup recipients")
	}
	seen := make(map[string]bool, len(values))
	for n, recipient := range recipients {
		canonical, ok := recipient.(fmt.Stringer)
		if !ok || canonical.String() != values[n] || seen[values[n]] {
			return fmt.Errorf("noncanonical backup recipients")
		}
		seen[values[n]] = true
	}
	return nil
}

// ValidateWriteProfile checks the profile before destination mutation.
func ValidateWriteProfile(cfg Config) error {
	if _, err := FormatForProfile(cfg.CryptoProfile); err != nil {
		return err
	}
	// Classic recipient-only writers and their historical validation remain valid.
	if cfg.CryptoProfile == CryptoProfileClassic {
		return nil
	}
	values := normalizedStrings(cfg.Recipients)
	if err := validateProfileRecipients(values, cfg.CryptoProfile); err != nil {
		return err
	}
	recipient, err := RecipientFromIdentityProfile(cfg.Identity, cfg.CryptoProfile)
	if err != nil {
		return fmt.Errorf("hybrid backup identity required: %w", err)
	}
	for _, value := range values {
		if value == recipient {
			return nil
		}
	}
	return fmt.Errorf("hybrid backup identity is not an encryption recipient")
}

// drainHybridPayload requires the authenticated age EOF for the new format.
// The classic helper retains its historical decoder behavior.
func drainHybridPayload(profile CryptoProfile, src io.Reader) (int64, error) {
	if profile == CryptoProfileClassic {
		return 0, nil
	}
	return io.Copy(io.Discard, src)
}

func strictHybridIdentity(identity age.Identity) bool {
	_, ok := identity.(profileIdentity)
	return ok
}

func ciphertextForIdentity(identity age.Identity, src io.Reader, size int64) io.Reader {
	if strictHybridIdentity(identity) {
		return &ciphertextSizeReader{source: src, remaining: size}
	}
	return src
}

// validateArchiveRoot refuses profile conversion, including a destination with
// unpublished data but no manifest. A new Git repository may contain only its
// Git metadata, the persistent backup-writer lock, and empty data directories
// left by an unsuccessful first publication before its first snapshot.
func validateArchiveRoot(cfg Config) error {
	current, err := ReadManifest(cfg.Repo)
	if err == nil {
		return validateCurrentProfile(cfg.CryptoProfile, current)
	}
	if !os.IsNotExist(err) {
		return err
	}
	if cfg.CryptoProfile != CryptoProfileHybrid {
		return nil
	}
	entries, err := os.ReadDir(cfg.Repo)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	repo, err := pathjoin.ResolveDir(cfg.Repo)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".git" {
			if err := validateInitialGitDir(filepath.Join(repo, ".git")); err != nil {
				return fmt.Errorf("initial hybrid backup requires a new archive root: %w", err)
			}
			continue
		}
		if entry.Name() == "data" && entry.IsDir() {
			if err := filepath.WalkDir(filepath.Join(repo, "data"), func(_ string, item os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if !item.IsDir() {
					return fmt.Errorf("initial hybrid backup requires a new archive root")
				}
				return nil
			}); err != nil {
				return err
			}
			continue
		}
		if entry.Name() != ".crawlkit-backup.lock" {
			return fmt.Errorf("initial hybrid backup requires a new archive root")
		}
	}
	return nil
}

// Accept only standalone, unborn Git metadata with no objects or references.
// Looking only at HEAD would miss another branch, a reflog, or dangling objects.
// Linked worktrees, alternates, packed refs and other retained metadata are
// refused. A caller can initialize Git after the first snapshot instead.
func validateInitialGitDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Git metadata is not a standalone directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "HEAD", "config", "description":
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("unexpected Git metadata %s", entry.Name())
			}
		case "hooks", "info":
			if !entry.IsDir() {
				return fmt.Errorf("unexpected Git metadata %s", entry.Name())
			}
			if entry.Name() == "info" {
				items, err := os.ReadDir(filepath.Join(dir, "info"))
				if err != nil {
					return err
				}
				for _, item := range items {
					info, err := item.Info()
					if err != nil {
						return err
					}
					if item.Name() != "exclude" || !info.Mode().IsRegular() {
						return fmt.Errorf("Git info contains retained metadata")
					}
				}
			}
		case "objects", "refs":
			// These are verified below, including every descendant.
		case "branches":
			// Some Git templates include this legacy directory. Only its
			// empty, nonsymlink form belongs to an unused repository.
			if !entry.IsDir() {
				return fmt.Errorf("unexpected Git metadata %s", entry.Name())
			}
			items, err := os.ReadDir(filepath.Join(dir, "branches"))
			if err != nil {
				return err
			}
			if len(items) != 0 {
				return fmt.Errorf("Git branches contains retained metadata")
			}
		default:
			return fmt.Errorf("Git metadata is not empty: %s", entry.Name())
		}
	}
	head, err := os.ReadFile(filepath.Join(dir, "HEAD"))
	if err != nil {
		return err
	}
	ref := strings.TrimSuffix(string(head), "\n")
	branch, ok := strings.CutPrefix(ref, "ref: refs/heads/")
	if !ok || branch == "" || strings.ContainsAny(branch, "\x00\r\n\t ") {
		return fmt.Errorf("Git HEAD is not unborn")
	}
	config, err := os.Lstat(filepath.Join(dir, "config"))
	if err != nil || !config.Mode().IsRegular() {
		return fmt.Errorf("Git config is not a regular file")
	}
	for _, name := range []string{"objects", "refs"} {
		root := filepath.Join(dir, name)
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Git %s is not an empty directory", name)
		}
		if err := filepath.WalkDir(root, func(_ string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				return fmt.Errorf("Git %s contains retained objects or references", name)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func validateCurrentProfile(profile CryptoProfile, current Manifest) error {
	if profile == CryptoProfileClassic {
		return validatePriorProfile(profile, current)
	}
	return ValidateManifestProfile(profile, current)
}

func parseHybridRecipients(values []string) ([]age.Recipient, error) {
	out := make([]age.Recipient, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		recipient, err := age.ParseHybridRecipient(value)
		if err != nil {
			return nil, fmt.Errorf("parse hybrid age recipient: %w", err)
		}
		out = append(out, recipient)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one hybrid age recipient is required")
	}
	return out, nil
}

func parseHybridIdentity(data []byte) (age.Identity, string, error) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		identity, err := age.ParseHybridIdentity(line)
		if err != nil {
			return nil, "", fmt.Errorf("parse hybrid age identity: %w", err)
		}
		return identity, identity.Recipient().String(), nil
	}
	return nil, "", fmt.Errorf("age identity file is empty")
}

func generateHybridIdentity() (string, string, error) {
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", "", err
	}
	return identity.String(), identity.Recipient().String(), nil
}
