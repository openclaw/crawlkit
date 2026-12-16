package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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

func TestPruneDistinguishesHardLinkedSymlinkSpellings(t *testing.T) {
	for _, folder := range []bool{false, true} {
		for _, kept := range []string{"Keep.age", "Remove.age"} {
			t.Run(fmt.Sprintf("directory=%v/keep=%s", folder, kept), func(t *testing.T) {
				repo := t.TempDir()
				data := filepath.Join(repo, "data")
				if err := os.Mkdir(data, 0700); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(data, "target")
				if folder {
					if err := os.Mkdir(target, 0700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(target, []byte("retain"), 0600); err != nil {
					t.Fatal(err)
				}
				first := filepath.Join(data, "Keep.age")
				if err := os.Symlink("target", first); err != nil {
					t.Fatal(err)
				}
				if err := unix.Linkat(unix.AT_FDCWD, first, unix.AT_FDCWD, filepath.Join(data, "Remove.age"), 0); err != nil {
					t.Fatal(err)
				}
				selected := kept
				if _, err := os.Lstat(filepath.Join(data, strings.ToLower(kept))); err == nil {
					selected = strings.ToLower(kept)
				} else if !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if err := RemoveStaleShards(repo, []ShardEntry{{Path: "data/" + selected}}); err != nil {
					t.Fatal(err)
				}
				for _, leaf := range []string{"Keep.age", "Remove.age"} {
					link, err := os.Readlink(filepath.Join(data, leaf))
					if leaf == kept {
						if err != nil || link != "target" {
							t.Fatalf("retained name %s = %q, %v", leaf, link, err)
						}
					} else if !os.IsNotExist(err) {
						t.Fatalf("obsolete name %s = %q, %v", leaf, link, err)
					}
				}
				if _, err := os.Stat(target); err != nil {
					t.Fatal(err)
				}
				entries, err := os.ReadDir(data)
				if err != nil || len(entries) != 2 {
					t.Fatalf("remaining entries = %v, %v", entries, err)
				}
			})
		}
	}
}

func TestPruneWithLogicalWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "physical")
	for _, dir := range []string{"data", "physical/child", "physical/data"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink("physical/child", alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	t.Setenv("PWD", alias+"/..")
	if err := os.Symlink("..", "data/files"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("data/unclaimed.age", []byte("attachment"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards(".", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile("data/unclaimed.age"); err != nil || string(got) != "attachment" {
		t.Fatalf("reserved file: %q, %v", got, err)
	}
}

func TestPruneShortPathFromDeepWorkingDirectory(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for room := unix.PathMax - 3 - len(dir); room > 1; room = unix.PathMax - 3 - len(dir) {
		dir = filepath.Join(dir, strings.Repeat("d", min(180, room-1)))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := os.MkdirAll("repo/data/files", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("repo/data/stale.age", []byte("obsolete"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards("repo", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("repo/data/stale.age"); !os.IsNotExist(err) {
		t.Fatalf("obsolete file: %v", err)
	}
}

func TestPruneLinkedSpellingsWithRestrictedScratch(t *testing.T) {
	for _, restricted := range []string{"umask", "parent"} {
		t.Run(restricted, func(t *testing.T) {
			repo := t.TempDir()
			parent := filepath.Join(repo, "data", "kept")
			if err := os.MkdirAll(parent, 0700); err != nil {
				t.Fatal(err)
			}
			first := filepath.Join(parent, "A.age")
			if err := os.Symlink("target", first); err != nil {
				t.Fatal(err)
			}
			if err := unix.Linkat(unix.AT_FDCWD, first, unix.AT_FDCWD, filepath.Join(parent, "B.age"), 0); err != nil {
				t.Fatal(err)
			}
			obsolete := filepath.Join(repo, "data", "old.age")
			if err := os.WriteFile(obsolete, []byte("stale"), 0600); err != nil {
				t.Fatal(err)
			}
			var keep []ShardEntry
			for _, leaf := range []string{"A.age", "B.age"} {
				alias := strings.ToLower(leaf)
				if _, err := os.Lstat(filepath.Join(parent, alias)); os.IsNotExist(err) {
					alias = leaf
				} else if err != nil {
					t.Fatal(err)
				}
				keep = append(keep, ShardEntry{Path: "data/kept/" + alias})
			}
			if restricted == "parent" {
				if err := os.Chmod(parent, 0555); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(parent, 0700); err != nil {
						t.Error(err)
					}
				})
			} else {
				mode := unix.Umask(0777)
				defer unix.Umask(mode)
			}
			if err := RemoveStaleShards(repo, keep); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(obsolete); !os.IsNotExist(err) {
				t.Fatalf("obsolete file: %v", err)
			}
			for _, leaf := range []string{"A.age", "B.age"} {
				if got, err := os.Readlink(filepath.Join(parent, leaf)); err != nil || got != "target" {
					t.Fatalf("retained link: %q, %v", got, err)
				}
			}
			for dir, count := range map[string]int{repo: 1, filepath.Join(repo, "data"): 1, parent: 2} {
				if names, err := os.ReadDir(dir); err != nil || len(names) != count {
					t.Fatalf("remaining entries: %v, %v", names, err)
				}
			}
		})
	}
}

func TestPruneOrdinaryAttachmentChildFromRestrictedWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	work := filepath.Join(parent, "work")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(parent, 0700); err != nil {
			t.Error(err)
		}
	}()
	if err := os.MkdirAll("repo/data/files", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("repo/data/old.age", []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleShards("repo", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("repo/data/old.age"); !os.IsNotExist(err) {
		t.Fatalf("obsolete file: %v", err)
	}
}

func TestPruneLinkedAttachmentDirectoryFromRestrictedWorkingDirectory(t *testing.T) {
	for _, tc := range []struct {
		target string
		closed bool
	}{{"attachments", false}, {"nested/attachments", false}, {"../attachments", false}, {"..", false}, {"attachments", true}} {
		target := tc.target
		t.Run(fmt.Sprintf("%s/closed=%v", target, tc.closed), func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "parent")
			work := filepath.Join(parent, "work")
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(work)
			if err := os.MkdirAll("repo/data/nested/attachments", 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir("repo/data/attachments", 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir("repo/attachments", 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, "repo/data/files"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("repo/data/files/keep.age", []byte("attachment"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("repo/data/stale.age", []byte("stale"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.closed {
				if err := os.Chmod("repo/data/files", 0); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod("repo/data/files", 0700)
			}
			if err := os.Chmod(parent, 0); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Chmod(parent, 0700); err != nil {
					t.Error(err)
				}
			}()
			if err := RemoveStaleShards("repo", nil); err != nil {
				t.Fatal(err)
			}
			if tc.closed {
				if err := os.Chmod("repo/data/files", 0700); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := os.ReadFile("repo/data/files/keep.age"); err != nil || string(got) != "attachment" {
				t.Fatalf("retained attachment: %q, %v", got, err)
			}
			got, err := os.ReadFile("repo/data/stale.age")
			if target == ".." {
				if err != nil || string(got) != "stale" {
					t.Fatalf("reserved tree: %q, %v", got, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("obsolete file: %q, %v", got, err)
			}
		})
	}
}
