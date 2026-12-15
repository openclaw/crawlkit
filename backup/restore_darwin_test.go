package backup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRestoreExistingDirectoryWithoutListingOnDarwin(t *testing.T) {
	cfg := publicationConfig(t)
	source := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(source, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, requested := range []string{"Media", "media"} {
		t.Run(requested, func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "Media")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(parent, "Photo")
			if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(filepath.Join(root, requested))
			if statErr != nil && !os.IsNotExist(statErr) {
				t.Fatal(statErr)
			}
			alias := requested != "Media" && statErr == nil
			input := []File{{Path: requested + "/Photo", Source: source}}
			m, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, input, Manifest{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, 0o300); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
			if _, err := os.ReadDir(root); os.Geteuid() != 0 && !errors.Is(err, os.ErrPermission) {
				t.Fatalf("list restricted parent: %v", err)
			}
			count, err := RestoreFiles(t.Context(), cfg, m, root)
			if alias {
				if count != 0 || err == nil {
					t.Fatalf("restore through alternate spelling = %d, %v", count, err)
				}
			} else if count != 1 || err != nil {
				t.Fatalf("restore by selected name = %d, %v", count, err)
			}
			want := "old"
			if requested == "Media" {
				want = "new"
			}
			if got, err := os.ReadFile(old); err != nil || string(got) != want {
				t.Fatalf("existing entry = %q, %v; want %q", got, err, want)
			}
			if !alias {
				got, err := os.ReadFile(filepath.Join(root, requested, "Photo"))
				if err != nil || string(got) != "new" {
					t.Fatalf("published entry = %q, %v", got, err)
				}
			}
		})
	}
}

func TestRestoreChecksSpellingWithinSelectedRoot(t *testing.T) {
	for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
		cfg := profileConfig(t, profile)
		base := t.TempDir()
		root := filepath.Join(base, "physical")
		child := filepath.Join(root, "child")
		if err := os.MkdirAll(child, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		if err := os.Symlink(child, link); err != nil {
			t.Fatal(err)
		}
		source := filepath.Join(base, "source")
		if err := os.WriteFile(source, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := WriteSnapshotWithFiles(t.Context(), cfg, nil, []File{{Path: "a", Source: source}}, Manifest{})
		if err != nil {
			t.Fatal(err)
		}
		upper := filepath.Join(root, "A")
		if err := os.WriteFile(upper, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(filepath.Join(root, "a"))
		if statErr != nil && !os.IsNotExist(statErr) {
			t.Fatal(statErr)
		}
		count, err := RestoreFiles(t.Context(), cfg, m, link+"/..")
		if statErr == nil {
			if count != 0 || err == nil {
				t.Fatalf("profile %q selected root accepted an alias: %d, %v", profile, count, err)
			}
		} else if count != 1 || err != nil {
			t.Fatalf("profile %q selected root refused a distinct name: %d, %v", profile, count, err)
		}
		if got, err := os.ReadFile(upper); err != nil || string(got) != "old" {
			t.Fatalf("profile %q changed existing entry: %q, %v", profile, got, err)
		}
		if _, err := os.Stat(filepath.Join(base, "a")); !os.IsNotExist(err) {
			t.Fatalf("profile %q lexical destination: %v", profile, err)
		}
	}
}
