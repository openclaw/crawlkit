package snapshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSyncSidecarTreePreservesLiteralDirectoryNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows normalizes trailing spaces in directory names")
	}
	for _, field := range []string{"source", "root", "target"} {
		for _, name := range []string{" " + field + " ", " "} {
			t.Run(field+"/"+name, func(t *testing.T) {
				t.Chdir(t.TempDir())
				opts := SidecarTreeOptions{SourceDir: "source", RootDir: "root", TargetDir: "target"}
				switch field {
				case "source":
					opts.SourceDir = name
				case "root":
					opts.RootDir = name
				case "target":
					opts.TargetDir = name
				}
				for _, dir := range []string{opts.SourceDir, "source", "root/target"} {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				for path, data := range map[string]string{
					"source/wrong.txt":      "different source",
					"root/target/stale.txt": "unrelated target",
				} {
					if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(opts.SourceDir, "page.txt"), []byte("literal source"), 0o600); err != nil {
					t.Fatal(err)
				}
				sidecars, err := SyncSidecarTree(context.Background(), opts)
				if err != nil {
					t.Fatal(err)
				}
				wantPath := filepath.Join(opts.TargetDir, "page.txt")
				got, err := os.ReadFile(filepath.Join(opts.RootDir, wantPath))
				if err != nil || string(got) != "literal source" {
					t.Fatalf("literal target content = %q, error = %v", got, err)
				}
				if len(sidecars) == 0 || sidecars[0].Path != filepath.ToSlash(wantPath) {
					t.Fatalf("sidecar paths = %+v, want %q", sidecars, wantPath)
				}
				if field != "source" {
					got, err := os.ReadFile("root/target/stale.txt")
					if err != nil || string(got) != "unrelated target" {
						t.Fatalf("unrelated target was changed: %q, %v", got, err)
					}
				}
			})
		}
	}
}

func TestSyncSidecarTreeRejectsWindowsDirectoryAliases(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Win32 path normalization")
	}
	for _, field := range []string{"source", "root", "target"} {
		for _, path := range []string{"pages ", "pages.", "pages /nested", `pages.\nested`, ".. ", " "} {
			t.Run(field+"/"+path, func(t *testing.T) {
				opts := SidecarTreeOptions{SourceDir: t.TempDir(), RootDir: t.TempDir(), TargetDir: "pages"}
				switch field {
				case "source":
					opts.SourceDir = path
				case "root":
					opts.RootDir = path
				case "target":
					opts.TargetDir = path
				}
				_, err := SyncSidecarTree(context.Background(), opts)
				if err == nil || !strings.Contains(err.Error(), "ambiguous trailing spaces or dots on Windows") {
					t.Fatalf("ambiguous %s path %q: %v", field, path, err)
				}
			})
		}
	}
}

func TestSyncSidecarTreeRootAliasesAndInvalidRoots(t *testing.T) {
	source := t.TempDir()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "page.txt"), []byte("retained"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := SidecarTreeOptions{SourceDir: source, RootDir: root, TargetDir: "pages"}
	if _, err := SyncSidecarTree(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(source, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	opts.SourceDir = alias
	sidecars, err := SyncSidecarTree(context.Background(), opts)
	if err != nil || len(sidecars) != 1 {
		t.Fatalf("root symlink: sidecars=%v, error=%v", sidecars, err)
	}
	for _, invalid := range []string{filepath.Join(source, "page.txt"), filepath.Join(source, "missing")} {
		opts.SourceDir = invalid
		if _, err := SyncSidecarTree(context.Background(), opts); err == nil {
			t.Errorf("invalid source %q accepted", invalid)
		}
		got, err := os.ReadFile(filepath.Join(root, "pages", "page.txt"))
		if err != nil || string(got) != "retained" {
			t.Fatalf("previous sidecar lost: %q, error=%v", got, err)
		}
	}
}

func TestSyncSidecarTreeInvalidRootDoesNotCreateTarget(t *testing.T) {
	root := t.TempDir()
	_, err := SyncSidecarTree(context.Background(), SidecarTreeOptions{
		SourceDir: filepath.Join(root, "missing"),
		RootDir:   root, TargetDir: "pages",
	})
	if err == nil {
		t.Fatal("missing source accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "pages")); !os.IsNotExist(err) {
		t.Fatalf("invalid source created target: %v", err)
	}
}

func TestSyncSidecarTreeRejectsMixedRootOverlap(t *testing.T) {
	for _, relativeSource := range []bool{true, false} {
		t.Run(fmt.Sprintf("relative-source-%t", relativeSource), func(t *testing.T) {
			base := t.TempDir()
			t.Chdir(base)
			source := filepath.Join(base, "source")
			if err := os.MkdirAll(source, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(source, "page.txt"), []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			root := source
			if relativeSource {
				source = "source"
			} else {
				root = "source"
			}
			_, err := SyncSidecarTree(context.Background(), SidecarTreeOptions{SourceDir: source, RootDir: root, TargetDir: "pages"})
			if err == nil || !strings.Contains(err.Error(), "overlap") {
				t.Fatalf("overlapping trees accepted: %v", err)
			}
			if _, err := os.Stat(filepath.Join(base, "source", "pages", "page.txt")); !os.IsNotExist(err) {
				t.Fatalf("source copied into itself: %v", err)
			}
		})
	}
}

func TestSyncSidecarTreeRejectsDestinationDirectorySymlinks(t *testing.T) {
	for _, external := range []bool{true, false} {
		t.Run(fmt.Sprintf("external-%t", external), func(t *testing.T) {
			source, root := t.TempDir(), t.TempDir()
			target := filepath.Join(root, "pages")
			linked := filepath.Join(target, "real")
			if external {
				linked = t.TempDir()
			}
			for _, dir := range []string{filepath.Join(source, "sub"), target, linked} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(source, "sub", "page.txt"), []byte("replacement"), 0o600); err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(linked, "page.txt")
			if err := os.WriteFile(sentinel, []byte("sentinel"), 0o600); err != nil {
				t.Fatal(err)
			}
			linkTarget := "real"
			if external {
				linkTarget = linked
			}
			alias := filepath.Join(target, "sub")
			if err := os.Symlink(linkTarget, alias); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			_, err := SyncSidecarTree(context.Background(), SidecarTreeOptions{SourceDir: source, RootDir: root, TargetDir: "pages"})
			if err == nil {
				t.Error("destination directory symlink accepted")
			}
			got, err := os.ReadFile(sentinel)
			if err != nil || string(got) != "sentinel" {
				t.Errorf("linked file changed: %q, %v", got, err)
			}
			if _, err := os.Lstat(alias); err != nil {
				t.Errorf("rejected alias pruned: %v", err)
			}
		})
	}
}

func TestSyncSidecarTreeUsesSelectedDirectories(t *testing.T) {
	for _, relative := range []bool{false, true} {
		t.Run(map[bool]string{false: "absolute", true: "relative"}[relative], func(t *testing.T) {
			base := t.TempDir()
			source, actualSource, sourceNeighbor := parentSelectedDir(t, filepath.Join(base, "input"), "src")
			target, actualTarget, targetNeighbor := parentSelectedDir(t, filepath.Join(base, "output"), "pack")
			for _, fixture := range []struct{ dir, value string }{
				{actualSource, "selected"}, {sourceNeighbor, "different"},
			} {
				if err := os.WriteFile(filepath.Join(fixture.dir, "item"), []byte(fixture.value), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if relative {
				t.Chdir(base)
				source = "input/link/../src"
				target = "output/link/../pack"
			}
			files, err := SyncSidecarTree(t.Context(), SidecarTreeOptions{
				SourceDir: source, RootDir: target, TargetDir: "pages",
			})
			if err != nil || len(files) != 1 {
				t.Fatalf("sidecar sync: %v, %v", files, err)
			}
			data, err := os.ReadFile(filepath.Join(actualTarget, "pages", "item"))
			if err != nil || string(data) != "selected" {
				t.Fatalf("selected sidecar = %q, %v", data, err)
			}
			entries, err := os.ReadDir(targetNeighbor)
			if err != nil || len(entries) != 0 {
				t.Fatalf("neighboring target changed: %v, %v", entries, err)
			}
		})
	}
}

func TestSidecarTempPrefixCannotAliasTarget(t *testing.T) {
	const suffix = "ABC234"
	for _, name := range []string{".SIDECAR-" + suffix, "..SIDECAR-" + suffix} {
		target := filepath.Join("assets", name)
		staged := sidecarTempPrefix(target) + suffix
		if strings.EqualFold(staged, name) {
			t.Errorf("temporary name %q aliases destination %q", staged, name)
		}
	}
}

func TestSyncSidecarTreeReplacesLongFileName(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(root, "assets")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat("s", 255)
	if err := os.WriteFile(filepath.Join(source, name), []byte("new"), 0o600); err != nil {
		t.Skipf("volume does not support this source name: %v", err)
	}
	dest := filepath.Join(dir, name)
	if err := os.WriteFile(dest, []byte("old"), 0o600); err != nil {
		t.Skipf("volume does not support this destination name: %v", err)
	}
	sidecars, err := SyncSidecarTree(t.Context(), SidecarTreeOptions{
		SourceDir: source, RootDir: root, TargetDir: "assets",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sidecars) != 1 || sidecars[0].Path != "assets/"+name || sidecars[0].Size != 3 {
		t.Fatalf("unexpected sidecars: %+v", sidecars)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "new" {
		t.Fatalf("replacement = %q, %v", got, err)
	}
}

func TestSyncSidecarTreeCancellationInCallbacks(t *testing.T) {
	for _, callback := range []string{"include", "prune"} {
		for _, selected := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", callback, selected), func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				opts := SidecarTreeOptions{SourceDir: t.TempDir(), RootDir: t.TempDir(), TargetDir: "pages"}
				chosen := func(string) bool {
					cancel()
					return selected
				}
				if callback == "include" {
					opts.Include = chosen
					if err := os.WriteFile(filepath.Join(opts.SourceDir, "page"), []byte("new"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					opts.Prune = chosen
				}
				parent := filepath.Join(opts.RootDir, opts.TargetDir)
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
				dest := filepath.Join(parent, "page")
				if err := os.WriteFile(dest, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := SyncSidecarTree(ctx, opts); !errors.Is(err, context.Canceled) {
					t.Errorf("sync returned %v, want cancellation", err)
				}
				if body, err := os.ReadFile(dest); err != nil || string(body) != "old" {
					t.Errorf("existing sidecar = %q, %v", body, err)
				}
			})
		}
	}
}

func TestSyncSidecarTreeRejectsOverlappingDirectorySpellings(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "shared")
	child := filepath.Join(parent, "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "SHARED")
	dir, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	alternate, err := os.Stat(alias)
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("volume distinguishes directory case")
	}
	if err != nil || !os.SameFile(dir, alternate) {
		t.Fatalf("alternate directory spelling: %v", err)
	}
	for _, tc := range []struct{ name, source, root, target string }{
		{"same", parent, base, "SHARED"},
		{"target within source", parent, alias, "child"},
		{"source within target", child, base, "SHARED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SyncSidecarTree(t.Context(), SidecarTreeOptions{
				SourceDir: tc.source, RootDir: tc.root, TargetDir: tc.target,
			})
			if err == nil || !strings.Contains(err.Error(), "overlap") {
				t.Fatalf("sync returned %v, want overlapping directories", err)
			}
		})
	}
}

func TestSidecarOverlapStopsAtCommonAncestor(t *testing.T) {
	volume := t.TempDir()
	common := filepath.Join(volume, "work")
	left := filepath.Join(common, "source")
	right := filepath.Join(common, "scratch", "pack")
	for _, dir := range []string{left, right} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, denied := range []string{volume, common} {
		stat := func(path string) (os.FileInfo, error) {
			if path == denied {
				t.Errorf("looked up denied ancestor %q", path)
				return nil, os.ErrPermission
			}
			return os.Stat(path)
		}
		for _, pair := range [][2]string{{left, right}, {right, left}} {
			got, err := pathsOverlap(pair[0], pair[1], stat)
			if err != nil || got {
				t.Fatalf("disjoint trees with denied ancestor %q: overlap = %v, error = %v", denied, got, err)
			}
		}
	}
}

func TestSidecarOverlapWithInaccessibleAncestor(t *testing.T) {
	base := t.TempDir()
	share := filepath.Join(base, "network", "share")
	local := filepath.Join(base, "local")
	remoteSource := filepath.Join(share, "source")
	for _, dir := range []string{remoteSource, local} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, alias := range []bool{false, true} {
		stat := func(path string) (os.FileInfo, error) {
			switch path {
			case share:
				return nil, os.ErrPermission
			case filepath.Join(local, "source"):
				if alias {
					return os.Stat(remoteSource)
				}
			}
			return os.Stat(path)
		}
		for _, pair := range [][2]string{{remoteSource, local}, {local, remoteSource}} {
			got, err := pathsOverlap(pair[0], pair[1], stat)
			if err != nil || got != alias {
				t.Fatalf("alias = %v: overlap = %v, error = %v", alias, got, err)
			}
		}
	}
}

func TestSidecarOverlapIgnoresDestinationLinksWhenParentIsInaccessible(t *testing.T) {
	for _, intermediate := range []bool{false, true} {
		base := t.TempDir()
		share := filepath.Join(base, "network", "share")
		local := filepath.Join(base, "local")
		source := filepath.Join(share, "pages", "source")
		for _, dir := range []string{source, local} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(local, "pages")
		target := filepath.Dir(source)
		if !intermediate {
			if err := os.Mkdir(link, 0o700); err != nil {
				t.Fatal(err)
			}
			link, target = filepath.Join(link, "source"), source
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		lstat := func(path string) (os.FileInfo, error) {
			if path == share {
				return nil, os.ErrPermission
			}
			return os.Lstat(path)
		}
		for _, pair := range [][2]string{{source, local}, {local, source}} {
			got, err := pathsOverlap(pair[0], pair[1], lstat)
			if err != nil || got {
				t.Fatalf("intermediate link = %v: overlap = %v, error = %v", intermediate, got, err)
			}
		}
	}
}
