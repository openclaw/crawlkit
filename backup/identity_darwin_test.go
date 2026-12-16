package backup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRelativeIdentityAfterWorkingDirectoryRemoval(t *testing.T) {
	for _, history := range []string{"removed", "replaced"} {
		for _, profile := range []CryptoProfile{CryptoProfileClassic, CryptoProfileHybrid} {
			t.Run(history+"/"+string(profile), func(t *testing.T) {
				root, err := filepath.Abs(t.TempDir())
				profileOK(t, err)
				cwd := filepath.Join(root, "working")
				profileOK(t, os.Mkdir(cwd, 0o700))
				t.Chdir(cwd)
				profileOK(t, os.Remove(cwd))
				if history == "replaced" {
					profileOK(t, os.Mkdir(cwd, 0o700))
				}
				recipient, err := EnsureIdentityProfile("keys/backup.age", profile)
				if recipient != "" || !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("identity from removed working directory returned a recipient %t, error %v", recipient != "", err)
				}
				if history == "removed" {
					if _, err := os.Stat(cwd); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("former directory recreated: %v", err)
					}
				} else {
					entries, err := os.ReadDir(cwd)
					profileOK(t, err)
					if len(entries) != 0 {
						t.Fatal("published into the replacement directory")
					}
				}
			})
		}
	}
}
