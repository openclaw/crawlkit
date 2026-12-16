package backup

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestEnsureIdentityConcurrentCreatorsAgree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "identity.age")
	const count = 16
	start := make(chan struct{})
	results := make([]string, count)
	errs := make([]error, count)
	var workers sync.WaitGroup
	for i := range count {
		workers.Go(func() {
			<-start
			results[i], errs[i] = EnsureIdentity(path)
		})
	}
	close(start)
	workers.Wait()
	want, err := RecipientFromIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range count {
		if errs[i] != nil || results[i] != want {
			t.Errorf("creator %d: recipient=%q error=%v, want surviving %q", i, results[i], errs[i], want)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("identity staging files leaked: %v, %v", entries, err)
	}
}

func TestPublishIdentityKeepsWinner(t *testing.T) {
	profiles := []struct {
		name    string
		profile CryptoProfile
	}{
		{"classic", CryptoProfileClassic},
		{"hybrid", CryptoProfileHybrid},
	}
	for _, winner := range profiles {
		for _, candidate := range profiles {
			t.Run(winner.name+"/"+candidate.name, func(t *testing.T) {
				base := t.TempDir()
				dir := filepath.Join(base, "keys")
				path := filepath.Join(dir, "winner.age")
				survivingRecipient, err := EnsureIdentityProfile(path, winner.profile)
				profileOK(t, err)
				// Keep a separate name for the original inode throughout publication.
				witness := filepath.Join(base, "original.age")
				profileOK(t, os.Link(path, witness))
				original := profileRead(t, path)

				alternate := filepath.Join(t.TempDir(), "alternate.age")
				candidateRecipient, err := EnsureIdentityProfile(alternate, candidate.profile)
				profileOK(t, err)
				secret := strings.TrimSuffix(string(profileRead(t, alternate)), "\n")
				// A concurrent creator has linked its identity before our publication.
				got, err := publishIdentity(path, secret, candidateRecipient, candidate.profile)
				if candidate.profile == winner.profile {
					profileOK(t, err)
					if got != survivingRecipient || got == candidateRecipient {
						t.Fatal("publisher did not return the surviving recipient")
					}
				} else {
					_, readErr := RecipientFromIdentityProfile(path, candidate.profile)
					if readErr == nil || err == nil || got != "" || err.Error() != readErr.Error() {
						t.Fatal("publisher did not return the surviving identity's profile error")
					}
				}
				after, err := os.Stat(path)
				profileOK(t, err)
				originalInfo, err := os.Stat(witness)
				profileOK(t, err)
				if !os.SameFile(originalInfo, after) || !bytes.Equal(original, profileRead(t, path)) {
					t.Fatal("losing publisher replaced the existing identity")
				}
				entries, err := os.ReadDir(dir)
				profileOK(t, err)
				if len(entries) != 1 {
					t.Fatal("losing publisher left a staging file")
				}
			})
		}
	}
}

func TestEnsureIdentityPreservesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.age")
	first, err := EnsureIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := EnsureIdentity(path)
	if err != nil || second != first {
		t.Fatalf("existing identity = %q, %v", second, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("existing identity changed")
	}
	if err := os.WriteFile(path, []byte("invalid existing identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureIdentity(path); err == nil {
		t.Fatal("invalid identity accepted")
	}
	after, err = os.ReadFile(path)
	if err != nil || string(after) != "invalid existing identity" {
		t.Fatalf("invalid identity was replaced: %q, %v", after, err)
	}
}

func TestBackupIdentityPreservesSelectedDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink and parent traversal")
	}
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		for _, spelling := range []string{"absolute", "home"} {
			t.Run(string(profile)+"/"+spelling, func(t *testing.T) {
				base := t.TempDir()
				selected := filepath.Join(base, "selected")
				child := filepath.Join(selected, "child")
				profileOK(t, os.MkdirAll(child, 0o700))
				profileOK(t, os.Symlink(child, filepath.Join(base, "link")))
				t.Setenv("HOME", base)
				path := base + "/link/../keys/test.age"
				if spelling == "home" {
					path = "~/link/../keys/test.age"
				}
				recipient, err := EnsureIdentityProfile(path, profile)
				profileOK(t, err)
				actual, err := RecipientFromIdentityProfile(filepath.Join(selected, "keys", "test.age"), profile)
				profileOK(t, err)
				if actual != recipient {
					t.Fatal("identity in the selected directory differs")
				}
				if _, err := os.Stat(filepath.Join(base, "keys")); !os.IsNotExist(err) {
					t.Fatalf("unexpected neighboring directory: %v", err)
				}
				// Put another valid fixture at the lexically cleaned path.
				other, err := EnsureIdentityProfile(filepath.Join(base, "keys", "test.age"), profile)
				profileOK(t, err)
				if other == recipient {
					t.Fatal("fixture recipients must differ")
				}
				for _, read := range []func(string, CryptoProfile) (string, error){EnsureIdentityProfile, RecipientFromIdentityProfile} {
					got, err := read(path, profile)
					profileOK(t, err)
					if got != recipient {
						t.Fatal("existing identity selected the neighboring directory")
					}
				}
			})
		}
	}
}

func TestExistingHomeRelativeIdentityNeedsExplicitMigration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink and parent traversal")
	}
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			base := t.TempDir()
			selected := filepath.Join(base, "selected")
			child := filepath.Join(selected, "child")
			profileOK(t, os.MkdirAll(child, 0o700))
			profileOK(t, os.Symlink(child, filepath.Join(base, "link")))
			t.Setenv("HOME", base)
			previousPath := filepath.Join(base, "keys", "fixture.age")
			previous, err := EnsureIdentityProfile(previousPath, profile)
			profileOK(t, err)
			name := "~/link/../keys/fixture.age"
			if _, err := EnsureIdentityProfile(name, profile); err == nil || !strings.Contains(err.Error(), previousPath) {
				t.Fatalf("expected existing identity location in migration error, got %v", err)
			}
			if _, err := os.Stat(filepath.Join(selected, "keys")); !os.IsNotExist(err) {
				t.Fatalf("created a directory for a replacement key: %v", err)
			}
			got, err := RecipientFromIdentityProfile(previousPath, profile)
			profileOK(t, err)
			if got != previous {
				t.Fatal("changed the previous identity")
			}
			// Selecting the previous file explicitly keeps the original recipient.
			got, err = EnsureIdentityProfile(previousPath, profile)
			profileOK(t, err)
			if got != previous {
				t.Fatal("explicit path did not retain its recipient")
			}
		})
	}
}

func TestPreparedIdentityTargetSurvivesParentLinkRetarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink traversal")
	}
	for _, parent := range []bool{false, true} {
		base := t.TempDir()
		first, second := filepath.Join(base, "first"), filepath.Join(base, "second")
		for _, d := range []string{first, second} {
			profileOK(t, os.MkdirAll(filepath.Join(d, "sub"), 0o700))
		}
		link := filepath.Join(base, "link")
		alias := func(d string) string {
			if parent {
				return filepath.Join(d, "sub")
			}
			return d
		}
		profileOK(t, os.Symlink(alias(first), link))
		path := link + "/identity"
		if parent {
			path = link + "/../identity"
		}
		selected, err := prepareIdentityTarget(path)
		profileOK(t, err)
		profileOK(t, os.Remove(link))
		profileOK(t, os.Symlink(alias(second), link))
		// Both the final link and a concurrent-winner lookup use this target.
		fixture := filepath.Join(first, "fixture")
		profileOK(t, os.WriteFile(fixture, []byte("first"), 0o600))
		profileOK(t, os.Link(fixture, selected))
		if got := profileRead(t, filepath.Join(first, "identity")); string(got) != "first" {
			t.Fatal("publication moved")
		}
		if _, err := os.Lstat(filepath.Join(second, "identity")); !os.IsNotExist(err) {
			t.Fatalf("unexpected second identity: %v", err)
		}
	}
}

func TestRelativeIdentityUsesPhysicalWorkingDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX logical working directory")
	}
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		t.Run(string(profile), func(t *testing.T) {
			root := t.TempDir()
			child := filepath.Join(root, "selected", "child")
			profileOK(t, os.MkdirAll(child, 0o700))
			alias := filepath.Join(root, "alias")
			profileOK(t, os.Symlink(child, alias))
			t.Chdir(alias)
			t.Setenv("PWD", alias)
			recipient, err := EnsureIdentityProfile("../keys/fixture.age", profile)
			profileOK(t, err)
			got, err := RecipientFromIdentityProfile("../keys/fixture.age", profile)
			profileOK(t, err)
			if got != recipient {
				t.Fatal("relative path reopened a different identity")
			}
			if _, err := os.Stat(filepath.Join(root, "keys")); !os.IsNotExist(err) {
				t.Fatalf("unexpected identity directory beside the working-directory alias: %v", err)
			}
		})
	}
}

func TestLegacyIdentityDirectoryAllowsCreation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink and parent traversal")
	}
	root := t.TempDir()
	child := filepath.Join(root, "selected", "child")
	profileOK(t, os.MkdirAll(child, 0o700))
	profileOK(t, os.Symlink(child, filepath.Join(root, "link")))
	profileOK(t, os.Mkdir(filepath.Join(root, "identity"), 0o700))
	t.Setenv("HOME", root)
	recipient, err := EnsureIdentity("~/link/../identity")
	profileOK(t, err)
	got, err := RecipientFromIdentity(filepath.Join(root, "selected", "identity"))
	profileOK(t, err)
	if got != recipient {
		t.Fatal("created a different recipient")
	}
}

func TestBoundIdentityParentSurvivesWorkingDirectoryAliasChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX logical working directory")
	}
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	profileOK(t, os.Mkdir(first, 0o700))
	profileOK(t, os.Mkdir(second, 0o700))
	link := filepath.Join(root, "current")
	profileOK(t, os.Symlink(first, link))
	t.Chdir(link)
	t.Setenv("PWD", link)
	parent, err := bindIdentityParent("keys")
	profileOK(t, err)
	profileOK(t, os.Remove(link))
	profileOK(t, os.Symlink(second, link))
	profileOK(t, os.Mkdir(parent, 0o700))
	created, err := os.Stat("keys")
	profileOK(t, err)
	expected, err := os.Stat(filepath.Join(first, "keys"))
	profileOK(t, err)
	if !os.SameFile(created, expected) {
		t.Fatal("relative identity parent moved with PWD")
	}
	if _, err := os.Stat(filepath.Join(second, "keys")); !os.IsNotExist(err) {
		t.Fatalf("unexpected replacement directory: %v", err)
	}
}
