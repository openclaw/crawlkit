package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openclaw/crawlkit/internal/testfs"
)

func TestRestoreWithWindowsDirectoryListingDenied(t *testing.T) {
	root := t.TempDir()
	testfs.DenyListing(t, root)
	checkRestoreWithoutListing(t, root)
}

func TestPruneThroughRepositoryJunction(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "real", "data")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(data, "unclaimed.age")
	if err := os.WriteFile(name, []byte("reserved"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, link := range []struct{ dir, name, target string }{{root, "via", "real"}, {data, "files", ".."}} {
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link.name, link.target)
		cmd.Dir = link.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v: %s", err, out)
		}
	}
	if err := RemoveStaleShards(filepath.Join(root, "via"), nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != "reserved" {
		t.Fatalf("reserved file: %q, %v", got, err)
	}
}
