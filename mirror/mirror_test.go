package mirror

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCreateImmutableTagPreservesNonCommitObjects(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	opts := Options{RepoPath: repo}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, opts, "archive: test"); err != nil {
		t.Fatal(err)
	}
	for _, object := range []string{"HEAD:manifest.json", "HEAD^{tree}"} {
		t.Run(object, func(t *testing.T) {
			id, err := output(ctx, repo, "git", "rev-parse", object)
			if err != nil {
				t.Fatal(err)
			}
			id = strings.TrimSpace(id)
			const tag = "snapshot/existing"
			if err := run(ctx, repo, "git", "update-ref", "refs/tags/"+tag, id); err != nil {
				t.Fatal(err)
			}
			if _, err := CreateImmutableTag(ctx, opts, tag); err == nil {
				t.Error("expected refusal to replace an existing non-commit tag")
			}
			got, err := output(ctx, repo, "git", "rev-parse", "refs/tags/"+tag)
			if err != nil || strings.TrimSpace(got) != id {
				t.Fatalf("tag changed: got %q, error %v, want %s", got, err, id)
			}
		})
	}
	t.Run("ref appears before update", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses a POSIX Git wrapper")
		}
		wrapped := opts
		wrapped.Git = filepath.Join(t.TempDir(), "git-wrapper")
		script := `#!/bin/sh
if [ "$1" = update-ref ] && [ "$2" = refs/tags/snapshot/appeared ]; then
	git update-ref "$2" HEAD:manifest.json "" || exit 1
fi
exec git "$@"
`
		if err := os.WriteFile(wrapped.Git, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if name, err := CreateImmutableTag(ctx, wrapped, "snapshot/appeared"); err == nil || name != "" {
			t.Errorf("creating contested tag = %q, %v, want an empty name and an error", name, err)
		}
		out, err := output(ctx, repo, "git", "rev-parse", "refs/tags/snapshot/appeared", "HEAD:manifest.json")
		ids := strings.Fields(out)
		if err != nil || len(ids) != 2 || ids[0] != ids[1] {
			t.Fatalf("tag and competing blob = %q, error %v", out, err)
		}
	})
	for range 2 {
		if tag, err := CreateImmutableTag(ctx, opts, "snapshot/new"); err != nil || tag != "snapshot/new" {
			t.Fatalf("creating or reusing same-commit tag = %q, %v", tag, err)
		}
	}
}

func TestEnsureRepoCommitDirty(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "share")
	opts := Options{RepoPath: repo, Branch: "main"}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		t.Fatal(err)
	}
	dirty, err := Dirty(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if dirty {
		t.Fatal("new repo should be clean")
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	committed, err := Commit(ctx, opts, "archive: test")
	if err != nil {
		t.Fatal(err)
	}
	if !committed {
		t.Fatal("expected commit")
	}
	dirty, err = Dirty(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if dirty {
		t.Fatal("repo should be clean after commit")
	}
}

func TestEnsureRepoReturnsMetadataLookupErrors(t *testing.T) {
	root := t.TempDir()
	paths := map[string]string{"invalid path": filepath.Join(root, "invalid\x00name")}
	if runtime.GOOS != "windows" {
		loop := filepath.Join(root, "loop")
		if err := os.Mkdir(loop, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(".git", filepath.Join(loop, ".git")); err != nil {
			t.Fatal(err)
		}
		paths["cyclic metadata link"] = loop
	}
	for label, repo := range paths {
		t.Run(label, func(t *testing.T) {
			metadata := filepath.Join(repo, ".git")
			_, statErr := os.Stat(metadata)
			var want *os.PathError
			if !errors.As(statErr, &want) || errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected a metadata lookup failure, got %v", statErr)
			}
			for _, remote := range []string{"", filepath.Join(root, "remote")} {
				opts := Options{RepoPath: repo, Remote: remote, Git: filepath.Join(root, "missing-git")}
				err := EnsureRepo(t.Context(), opts)
				var got *os.PathError
				if !errors.As(err, &got) || got.Op != want.Op || got.Path != want.Path || !errors.Is(err, want.Err) {
					t.Errorf("EnsureRepo(remote=%q) = %v, want %v", remote, err, statErr)
				}
			}
		})
	}
}

func TestEnsureRepoRejectsBlankPath(t *testing.T) {
	for _, path := range []string{"", " \t "} {
		if err := EnsureRepo(context.Background(), Options{RepoPath: path}); err == nil {
			t.Errorf("expected an error for blank repository path %q", path)
		}
	}
}

func TestMirrorPreservesRepositoryRootWhitespace(t *testing.T) {
	for _, root := range []string{" share", "share "} {
		for _, operation := range []string{"ensure", "commit"} {
			t.Run(operation+"/"+root, func(t *testing.T) {
				if runtime.GOOS == "windows" && strings.HasSuffix(root, " ") {
					t.Skip("Windows aliases trailing-space directory names")
				}
				t.Chdir(t.TempDir())
				ctx := context.Background()
				if err := run(ctx, "", "git", "init", "-b", "main", "share"); err != nil {
					t.Fatal(err)
				}
				opts := Options{RepoPath: root, Branch: "main"}
				if operation == "ensure" {
					if err := EnsureRepo(ctx, opts); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
						t.Fatalf("requested repository was not created: %v", err)
					}
					return
				}
				if err := run(ctx, "", "git", "init", "-b", "main", root); err != nil {
					t.Fatal(err)
				}
				for _, repo := range []string{root, "share"} {
					if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte(repo+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if committed, err := CommitPaths(ctx, opts, "archive: selected root", []string{"manifest.json"}); err != nil || !committed {
					t.Fatalf("commit = %v, %v", committed, err)
				}
				body, err := output(ctx, root, "git", "show", "HEAD:manifest.json")
				if err != nil {
					t.Fatalf("requested repository has no committed manifest: %v", err)
				}
				if strings.ReplaceAll(body, "\r\n", "\n") != root+"\n" {
					t.Fatalf("committed manifest = %q, want %q", body, root+"\n")
				}
				if _, err := output(ctx, "share", "git", "rev-parse", "--verify", "HEAD"); err == nil {
					t.Fatal("neighboring repository was committed")
				}
			})
		}
	}
}

func TestEnsureRepoUpdatesExistingOrigin(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "share")
	opts := Options{RepoPath: repo, Branch: "main"}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, repo, "git", "remote", "add", "origin", "https://example.invalid/old.git"); err != nil {
		t.Fatal(err)
	}
	opts.Remote = "https://example.invalid/new.git"
	if err := EnsureRemote(ctx, opts); err != nil {
		t.Fatal(err)
	}
	out, err := output(ctx, repo, "git", "remote", "get-url", "origin")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != opts.Remote {
		t.Fatalf("origin = %q, want %q", strings.TrimSpace(out), opts.Remote)
	}
}

func TestEnsureRepoDefaultsToMain(t *testing.T) {
	remote := filepath.Join(t.TempDir(), "empty.git")
	if err := run(t.Context(), "", "git", "init", "--bare", "-b", "trunk", remote); err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"", remote} {
		repo := filepath.Join(t.TempDir(), "share")
		if err := EnsureRepo(t.Context(), Options{RepoPath: repo, Remote: origin}); err != nil {
			t.Fatal(err)
		}
		branch, err := output(t.Context(), repo, "git", "symbolic-ref", "HEAD")
		if err != nil || strings.TrimSpace(branch) != "refs/heads/main" {
			t.Fatalf("default branch with remote %q = %q, %v", origin, branch, err)
		}
	}
}

func TestEnsureRepoAppliesPrivateDirectoryMode(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "share")
	if err := EnsureRemote(ctx, Options{RepoPath: repo, Remote: remote, Branch: "main", DirMode: 0o750}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(repo)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o750 {
		t.Fatalf("repo mode = %o, want 750", mode)
	}
	localRepo := filepath.Join(dir, "local-share")
	if err := os.Mkdir(localRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRepo(ctx, Options{RepoPath: localRepo, Branch: "main", DirMode: 0o750}); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(localRepo)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o750 {
		t.Fatalf("local repo mode = %o, want 750", mode)
	}
}

func TestEnsureRepoClonesRequestedRemoteBranch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	seed := filepath.Join(dir, "seed")
	remote := filepath.Join(dir, "remote.git")
	repo := filepath.Join(dir, "share")
	if err := run(ctx, "", "git", "init", "-b", "main", seed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "manifest.json"), []byte("release\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, Options{RepoPath: seed, Branch: "main"}, "release"); err != nil || !committed {
		t.Fatalf("commit = %v, %v", committed, err)
	}
	if err := run(ctx, seed, "git", "branch", "release"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "manifest.json"), []byte("main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, Options{RepoPath: seed, Branch: "main"}, "main"); err != nil || !committed {
		t.Fatalf("commit = %v, %v", committed, err)
	}
	if err := run(ctx, "", "git", "clone", "--bare", seed, remote); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRepo(ctx, Options{RepoPath: repo, Remote: remote, Branch: "release"}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(repo, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(body), "\r\n", "\n") != "release\n" {
		t.Fatalf("manifest = %q, want release", body)
	}
}

func TestPushWritesCurrentBranchToOrigin(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	repo := filepath.Join(dir, "share")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	opts := Options{RepoPath: repo, Remote: remote, Branch: "main"}
	if err := EnsureRemote(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, opts, "archive: push"); err != nil {
		t.Fatal(err)
	} else if !committed {
		t.Fatal("expected commit")
	}
	if err := Push(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := output(ctx, remote, "git", "rev-parse", "--verify", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
}

func TestNonFastForwardRequiresDivergence(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   bool
	}{
		{"! [rejected] main -> main (non-fast-forward)\nerror: failed to push some refs", true},
		{"! [rejected] main -> main (fetch first)\nerror: failed to push some refs", true},
		{"! [remote rejected] main -> main (pre-receive hook declined)\nerror: failed to push some refs", false},
		{"fatal: Authentication failed\nerror: failed to push some refs", false},
		{"error: failed to push some refs", false},
	} {
		if got := isNonFastForward(tc.output); got != tc.want {
			t.Errorf("divergence classification for %q = %v, want %v", tc.output, got, tc.want)
		}
	}
}

func TestPushDoesNotRetryServerRejection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX server hook fixture")
	}
	for _, mode := range []string{"branch", "snapshot", "current snapshot"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			remote := filepath.Join(dir, "remote.git")
			if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
				t.Fatal(err)
			}
			opts := Options{RepoPath: filepath.Join(dir, "publisher"), Remote: remote, Branch: "main"}
			if err := EnsureRemote(ctx, opts); err != nil {
				t.Fatal(err)
			}
			writeTestCommit(t, ctx, opts, "manifest.json", "base\n", "base")
			if err := Push(ctx, opts); err != nil {
				t.Fatal(err)
			}
			writeTestCommit(t, ctx, opts, "manifest.json", "next\n", "next")
			if _, err := CreateImmutableTag(ctx, opts, "snapshot/rejected"); err != nil {
				t.Fatal(err)
			}
			hook := "#!/bin/sh\necho attempt >> push-attempts\necho 'synthetic server policy rejection' >&2\nexit 1\n"
			if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := run(ctx, remote, "git", "config", "core.hooksPath", filepath.Join(remote, "hooks")); err != nil {
				t.Fatal(err)
			}
			var err error
			switch mode {
			case "branch":
				err = Push(ctx, opts)
			case "snapshot":
				err = PushSnapshot(ctx, opts, "snapshot/rejected")
			case "current snapshot":
				err = PushCurrentSnapshot(ctx, opts, "snapshot/rejected")
			}
			if err == nil || !strings.Contains(err.Error(), "synthetic server policy rejection") {
				t.Fatalf("server rejection not reported: %v", err)
			}
			attempts, err := os.ReadFile(filepath.Join(remote, "push-attempts"))
			if err != nil || string(attempts) != "attempt\n" {
				t.Fatalf("push attempts = %q, %v; want exactly one", attempts, err)
			}
		})
	}
}

func TestCommitPathsDoesNotStageUnrelatedFiles(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "share")
	opts := Options{RepoPath: repo, Branch: "main"}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("local draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	committed, err := CommitPaths(ctx, opts, "archive: manifest", []string{"manifest.json"})
	if err != nil {
		t.Fatal(err)
	}
	if !committed {
		t.Fatal("expected commit")
	}
	tree, err := output(ctx, repo, "git", "ls-tree", "--name-only", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tree, "manifest.json") {
		t.Fatalf("manifest was not committed: %q", tree)
	}
	if strings.Contains(tree, "notes.txt") {
		t.Fatalf("unrelated file was committed: %q", tree)
	}
	status, err := output(ctx, repo, "git", "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(status) != "?? notes.txt" {
		t.Fatalf("status = %q, want only untracked notes.txt", strings.TrimSpace(status))
	}
}

func TestCommitPathsPreservesWhitespace(t *testing.T) {
	names := []string{" report.json"}
	if runtime.GOOS != "windows" {
		names = append(names, "report.json ", " ")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			opts := Options{RepoPath: t.TempDir()}
			if err := EnsureRepo(ctx, opts); err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{name, "report.json"} {
				if err := os.WriteFile(filepath.Join(opts.RepoPath, file), []byte("original"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if committed, err := Commit(ctx, opts, "archive: initial"); err != nil || !committed {
				t.Fatalf("initial commit = %v, %v", committed, err)
			}
			for _, file := range []string{name, "report.json"} {
				if err := os.WriteFile(filepath.Join(opts.RepoPath, file), []byte("updated"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := run(ctx, opts.RepoPath, "git", "add", "--", "report.json"); err != nil {
				t.Fatal(err)
			}
			if committed, err := CommitPaths(ctx, opts, "archive: selected file", []string{name}); err != nil || !committed {
				t.Fatalf("selected commit = %v, %v", committed, err)
			}
			for file, want := range map[string]string{name: "updated", "report.json": "original"} {
				body, _, err := ReadFileAt(ctx, opts, "HEAD", file)
				if err != nil || string(body) != want {
					t.Errorf("committed %q = %q, %v; want %q", file, body, err, want)
				}
			}
			stagedFiles, err := output(ctx, opts.RepoPath, "git", "diff", "--cached", "--name-only", "-z")
			if err != nil || stagedFiles != "report.json\x00" {
				t.Errorf("staged files = %q, %v; want unrelated file preserved", stagedFiles, err)
			}
		})
	}
}

func TestCommitPathsDoesNotCommitPrestagedUnrelatedFiles(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "share")
	opts := Options{RepoPath: repo, Branch: "main"}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("local draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, repo, "git", "add", "notes.txt"); err != nil {
		t.Fatal(err)
	}
	committed, err := CommitPaths(ctx, opts, "archive: manifest", []string{"manifest.json"})
	if err != nil {
		t.Fatal(err)
	}
	if !committed {
		t.Fatal("expected commit")
	}
	tree, err := output(ctx, repo, "git", "ls-tree", "--name-only", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tree, "notes.txt") {
		t.Fatalf("unrelated file was committed: %q", tree)
	}
	status, err := output(ctx, repo, "git", "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(status) != "A  notes.txt" {
		t.Fatalf("status = %q, want staged notes.txt", strings.TrimSpace(status))
	}
}

func TestCommitPathsTreatsPathsLiterally(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selected string
		neighbor string
	}{
		{name: "file", selected: "notes[1].md", neighbor: "notes1.md"},
		{name: "directory", selected: "archives[1]", neighbor: "archives1/note.md"},
	} {
		for _, prestaged := range []bool{false, true} {
			name := tc.name + "/untracked"
			if prestaged {
				name = tc.name + "/prestaged"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				opts := Options{RepoPath: t.TempDir()}
				if err := EnsureRepo(ctx, opts); err != nil {
					t.Fatal(err)
				}
				selectedFile := tc.selected
				if tc.name == "directory" {
					selectedFile += "/note.md"
				}
				for _, file := range []string{selectedFile, tc.neighbor} {
					path := filepath.Join(opts.RepoPath, filepath.FromSlash(file))
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if prestaged {
					if err := run(ctx, opts.RepoPath, "git", "add", "--", tc.neighbor); err != nil {
						t.Fatal(err)
					}
				}
				if committed, err := CommitPaths(ctx, opts, "archive: selected path", []string{tc.selected}); err != nil || !committed {
					t.Fatalf("commit = %v, %v", committed, err)
				}
				tree, err := output(ctx, opts.RepoPath, "git", "ls-tree", "-r", "--name-only", "HEAD")
				if err != nil {
					t.Fatal(err)
				}
				if tree != selectedFile+"\n" {
					t.Errorf("committed tree = %q, want only %q", tree, selectedFile)
				}
				staged, err := output(ctx, opts.RepoPath, "git", "diff", "--cached", "--name-only")
				if err != nil {
					t.Fatal(err)
				}
				wantStaged := ""
				if prestaged {
					wantStaged = tc.neighbor + "\n"
				}
				if staged != wantStaged {
					t.Errorf("remaining staged files = %q, want %q", staged, wantStaged)
				}
				if committed, err := CommitPaths(ctx, opts, "archive: unchanged selection", []string{tc.selected}); err != nil || committed {
					t.Errorf("unchanged selected path commit = %v, %v; want false, nil", committed, err)
				}
			})
		}
	}
}

func TestPullCurrentUsesExistingOrigin(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	repo := filepath.Join(dir, "share")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, "", "git", "clone", remote, seed); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "checkout", "-B", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "manifest.json"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "add", "manifest.json"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "-c", "commit.gpgsign=false", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-m", "one"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "push", "-u", "origin", "main"); err != nil {
		t.Fatal(err)
	}
	if err := Pull(ctx, Options{RepoPath: repo, Remote: remote, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "manifest.json"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "add", "manifest.json"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "-c", "commit.gpgsign=false", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-m", "two"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "push", "origin", "main"); err != nil {
		t.Fatal(err)
	}
	if err := PullCurrent(ctx, Options{RepoPath: repo, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(data), "\r\n", "\n") != "two\n" {
		t.Fatalf("manifest = %q, want updated content", data)
	}
}

func TestPullCurrentPreservesUnpublishedLocalBranch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	repo := filepath.Join(dir, "share")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	opts := Options{RepoPath: repo, Remote: remote, Branch: "private"}
	if err := EnsureRemote(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, opts, "local snapshot"); err != nil || !committed {
		t.Fatalf("commit = %v, %v", committed, err)
	}
	headBefore, err := output(ctx, repo, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := PullCurrent(ctx, Options{RepoPath: repo, Branch: "private"}); err != nil {
		t.Fatal(err)
	}
	const other = "origin\u00a0"
	if err := run(ctx, repo, "git", "remote", "add", other, remote); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, repo, "git", "config", "branch.private.remote", other); err != nil {
		t.Fatal(err)
	}
	if err := PullCurrent(ctx, Options{RepoPath: repo, Branch: "private"}); err != nil {
		t.Fatalf("branch tracking %q: %v", other, err)
	}
	headAfter, err := output(ctx, repo, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(headAfter) != strings.TrimSpace(headBefore) {
		t.Fatalf("HEAD moved from %s to %s", strings.TrimSpace(headBefore), strings.TrimSpace(headAfter))
	}
}

func TestPullCurrentRejectsDeletedTrackedBranch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	repo := filepath.Join(dir, "share")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, "", "git", "clone", remote, seed); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "checkout", "-B", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "manifest.json"), []byte("remote\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	seedOpts := Options{RepoPath: seed, Remote: remote, Branch: "main"}
	if committed, err := Commit(ctx, seedOpts, "remote snapshot"); err != nil || !committed {
		t.Fatalf("commit = %v, %v", committed, err)
	}
	if err := Push(ctx, seedOpts); err != nil {
		t.Fatal(err)
	}
	if err := Pull(ctx, Options{RepoPath: repo, Remote: remote, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, repo, "git", "branch", "--set-upstream-to", "origin/main", "main"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, remote, "git", "update-ref", "-d", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	err := PullCurrent(ctx, Options{RepoPath: repo, Branch: "main"})
	if err == nil || !strings.Contains(err.Error(), "tracked remote branch origin/main is missing") {
		t.Fatalf("PullCurrent error = %v", err)
	}
}

func TestMirrorRecognizesOnlyTheExactOriginName(t *testing.T) {
	opts := Options{RepoPath: t.TempDir()}
	ctx := t.Context()
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, opts.RepoPath, "git", "remote", "add", "other\u00a0origin", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := Fetch(ctx, opts); err != nil {
		t.Fatalf("fetch without origin: %v", err)
	}
	if err := SyncForWrite(ctx, opts); err != nil {
		t.Fatalf("sync without origin: %v", err)
	}
}

func TestTagsAtPreservesRefNames(t *testing.T) {
	ctx := t.Context()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, opts, "manifest.json", "{}", "seed")
	if err := run(ctx, opts.RepoPath, "git", "config", "column.tag", "always"); err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha", "archive/nonbreak\u00a0name", "archive/wide\u3000name"}
	for _, tag := range want {
		if _, err := CreateImmutableTag(ctx, opts, tag); err != nil {
			t.Fatal(err)
		}
	}
	tags, err := TagsAt(ctx, opts, "HEAD")
	if err != nil || !slices.Equal(tags, want) {
		t.Fatalf("TagsAt = %q, %v; want %q", tags, err, want)
	}
}

func TestSyncForWriteReturnsPostFetchLookupErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git wrapper")
	}
	ctx := t.Context()
	dir := t.TempDir()
	remote := filepath.Join(dir, "origin.git")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	seed := Options{RepoPath: filepath.Join(dir, "seed"), Remote: remote, Branch: "main"}
	if err := EnsureRepo(ctx, seed); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, seed, "one", "one", "first")
	if err := Push(ctx, seed); err != nil {
		t.Fatal(err)
	}
	local := Options{RepoPath: filepath.Join(dir, "local"), Branch: "main"}
	if err := run(ctx, "", "git", "clone", "--branch", "main", remote, local.RepoPath); err != nil {
		t.Fatal(err)
	}
	old, err := ResolveCommit(ctx, local, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, seed, "two", "two", "second")
	if err := Push(ctx, seed); err != nil {
		t.Fatal(err)
	}
	newest, err := ResolveCommit(ctx, seed, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	local.Git = filepath.Join(dir, "git-wrapper")
	script := `#!/bin/sh
if [ "$1" = show-ref ]; then
	for arg do
		if [ "$arg" = refs/remotes/origin/main ]; then
			if [ -n "$REF_LOOKUP_STARTED" ]; then
				: > "$REF_LOOKUP_STARTED"
				exec sleep 30
			fi
			echo "lookup failed" >&2
			exit 42
		fi
	done
fi
exec git "$@"
`
	if err := os.WriteFile(local.Git, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REF_LOOKUP_STARTED", "")
	var exit *exec.ExitError
	if err := SyncForWrite(ctx, local); !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Errorf("failed tracking ref lookup = %v, want exit 42", err)
	}
	marker := filepath.Join(dir, "started")
	t.Setenv("REF_LOOKUP_STARTED", marker)
	checkLookupCancellation(t, marker, func(ctx context.Context) error { return SyncCurrentForWrite(ctx, local) })
	local.Git = "git"
	local.Branch = "unpublished"
	t.Setenv("GIT_TRACE", "1")
	if err := SyncForWrite(ctx, local); err != nil {
		t.Fatalf("genuinely absent remote branch: %v", err)
	}
	for ref, want := range map[string]string{"HEAD": old, "refs/remotes/origin/main": newest} {
		if got, err := ResolveCommit(ctx, local, ref); err != nil || got != want {
			t.Errorf("%s = %s, %v; want %s", ref, got, err, want)
		}
	}
	if err := run(ctx, seed.RepoPath, "git", "push", "origin", "main:refs/heads/release"); err != nil {
		t.Fatal(err)
	}
	linked := Options{RepoPath: filepath.Join(dir, "linked"), Branch: "release/topic"}
	if err := run(ctx, local.RepoPath, "git", "worktree", "add", "-b", linked.Branch, linked.RepoPath, "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := SyncForWrite(ctx, linked); err != nil {
		t.Fatalf("local branch beneath a remote ref name: %v", err)
	}
	if err := SyncCurrentForWrite(ctx, linked); err != nil {
		t.Fatalf("linked current branch beneath a remote ref name: %v", err)
	}
	if got, err := ResolveCommit(ctx, linked, "HEAD"); err != nil || got != old {
		t.Errorf("linked HEAD = %q, %v; want %q", got, err, old)
	}

}

func TestRefExistsDistinguishesMissingFromBroken(t *testing.T) {
	t.Setenv("GIT_DEFAULT_REF_FORMAT", "files")
	ctx := t.Context()
	opts := normalize(Options{RepoPath: t.TempDir(), Branch: "main"})
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, opts, "one", "one", "first")
	if err := run(ctx, opts.RepoPath, opts.Git, "pack-refs", "--all"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "branch", "release", "main"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "symbolic-ref", "refs/heads/dangling", "refs/heads/nonexistent"); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(opts.RepoPath, ".git", "refs", "heads", "broken")
	if err := os.WriteFile(broken, []byte("invalid ref\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missingObject, err := output(ctx, opts.RepoPath, opts.Git, "hash-object", "--no-filters", broken)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(broken), "missing-object"), []byte(missingObject), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(opts.RepoPath, ".git", "refs", "heads", "restricted")
	if err := os.WriteFile(unreadable, []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	_, readErr := os.ReadFile(unreadable)
	t.Setenv("GIT_TRACE", "1")
	for name, probe := range map[string]func(context.Context, Options, string) (bool, error){
		"git": refExists, "legacy": legacyRefExists,
	} {
		t.Run(name, func(t *testing.T) {
			if os.IsPermission(readErr) {
				if got, err := probe(ctx, opts, "refs/heads/restricted"); got || err == nil {
					t.Errorf("unreadable ref = %v, %v", got, err)
				}
			}
			for _, tc := range []struct {
				ref           string
				want, wantErr bool
			}{
				{"refs/heads/main", true, false},
				{"refs/heads/missing", false, false},
				{"refs/heads/broken", false, true},
				{"refs/heads/missing-object", false, true},
				{"refs/heads/dangling", false, true},
				{"refs/heads/release/topic", false, false},
			} {
				got, err := probe(ctx, opts, tc.ref)
				if got != tc.want || (err != nil) != tc.wantErr {
					t.Errorf("%s = %v, %v", tc.ref, got, err)
				}
			}
		})
	}
	t.Run("unsupported-option", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses a POSIX Git wrapper")
		}
		dir := t.TempDir()
		marker := filepath.Join(dir, "attempted")
		t.Setenv("REF_PROBE_MARKER", marker)
		fallback := opts
		fallback.Git = filepath.Join(dir, "git-probe")
		script := `#!/bin/sh
if [ "$1" = show-ref ] && [ "$2" = --exists ] && [ "$3" = refs/heads/main ]; then
	: > "$REF_PROBE_MARKER"
	exit 129
fi
exec git "$@"
`
		if err := os.WriteFile(fallback.Git, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if found, err := refExists(t.Context(), fallback, "refs/heads/main"); err != nil || !found {
			t.Fatalf("packed ref after unsupported option = %v, %v", found, err)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("missing --exists probe: %v", err)
		}
	})
}

func TestLegacyRefLookupPreservesCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git wrapper")
	}
	for _, stage := range []string{"check-ref-format", "rev-parse"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			opts := normalize(Options{RepoPath: filepath.Join(dir, "repo")})
			if err := EnsureRepo(ctx, opts); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(dir, "started")
			t.Setenv("REF_PROBE_MARKER", marker)
			t.Setenv("REF_PROBE_STAGE", stage)
			opts.Git = filepath.Join(dir, "probe")
			if err := os.WriteFile(opts.Git, []byte(`#!/bin/sh
if [ "$1" = "$REF_PROBE_STAGE" ]; then
	: > "$REF_PROBE_MARKER"
	exec sleep 30
fi
exec git "$@"
`), 0o700); err != nil {
				t.Fatal(err)
			}
			checkLookupCancellation(t, marker, func(ctx context.Context) error {
				_, err := legacyRefExists(ctx, opts, "refs/heads/unused")
				return err
			})
		})
	}
}

func checkLookupCancellation(t *testing.T, marker string, probe func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- probe(ctx) }()
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("operation ended before lookup: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for lookup")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled lookup = %v", err)
	}
}

func TestSyncForWriteRebasesUnpushedCommit(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	repo := filepath.Join(dir, "share")
	peer := filepath.Join(dir, "peer")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	opts := Options{RepoPath: seed, Remote: remote, Branch: "main"}
	if err := EnsureRemote(ctx, opts); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, opts, "manifest.json", "one\n", "archive: seed")
	if err := Push(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, "", "git", "clone", "--branch", "main", remote, repo); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, "", "git", "clone", "--branch", "main", remote, peer); err != nil {
		t.Fatal(err)
	}
	localOpts := Options{RepoPath: repo, Branch: "main"}
	writeTestCommit(t, ctx, localOpts, "local.txt", "local\n", "archive: local")
	if tag, err := CreateImmutableTag(ctx, localOpts, "snapshot/local"); err != nil || tag != "snapshot/local" {
		t.Fatalf("local tag = %q, %v", tag, err)
	}
	oldFirst, err := ResolveCommit(ctx, localOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, localOpts, "local-two.txt", "local two\n", "archive: local two")
	const secondTag = "snapshot/local\u00a0two"
	if tag, err := CreateImmutableTag(ctx, localOpts, secondTag); err != nil || tag != secondTag {
		t.Fatalf("second local tag = %q, %v", tag, err)
	}
	oldLocal, err := ResolveCommit(ctx, localOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "local.txt"), []byte("unrelated dirty edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	peerOpts := Options{RepoPath: peer, Branch: "main"}
	writeTestCommit(t, ctx, peerOpts, "remote.txt", "remote\n", "archive: remote")
	if err := Push(ctx, peerOpts); err != nil {
		t.Fatal(err)
	}
	if err := SyncForWrite(ctx, localOpts); err != nil {
		t.Fatal(err)
	}
	newLocal, err := ResolveCommit(ctx, localOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	tags, err := TagsAt(ctx, localOpts, newLocal)
	if err != nil || len(tags) != 1 || tags[0] != secondTag {
		t.Fatalf("tags at rebased HEAD = %q, %v", tags, err)
	}
	if newLocal == oldLocal {
		t.Fatal("local commit was not rebased")
	}
	firstTagged, err := ResolveCommit(ctx, localOpts, "snapshot/local")
	if err != nil {
		t.Fatal(err)
	}
	if firstTagged == oldFirst || firstTagged == newLocal {
		t.Fatalf("first local tag was not mapped to its rebased commit: %s", firstTagged)
	}
	secondTagged, err := ResolveCommit(ctx, localOpts, secondTag)
	if err != nil {
		t.Fatal(err)
	}
	if secondTagged != newLocal {
		t.Fatalf("second local tag = %s, want rebased HEAD %s", secondTagged, newLocal)
	}
	for _, name := range []string{"local.txt", "remote.txt"} {
		if _, err := os.Stat(filepath.Join(repo, name)); err != nil {
			t.Fatalf("%s missing after sync: %v", name, err)
		}
	}
	dirtyBody, err := os.ReadFile(filepath.Join(repo, "local.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(dirtyBody), "\r\n", "\n") != "unrelated dirty edit\n" {
		t.Fatalf("dirty edit was not restored: %q", dirtyBody)
	}
}

func TestSyncForWriteRetargetsTagsBeforeConflictedStashRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	repo := filepath.Join(dir, "share")
	peer := filepath.Join(dir, "peer")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	seedOpts := Options{RepoPath: seed, Remote: remote, Branch: "main"}
	if err := EnsureRemote(ctx, seedOpts); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, seedOpts, "manifest.json", "base\n", "seed")
	if err := Push(ctx, seedOpts); err != nil {
		t.Fatal(err)
	}
	for _, clone := range []string{repo, peer} {
		if err := run(ctx, "", "git", "clone", "--branch", "main", remote, clone); err != nil {
			t.Fatal(err)
		}
	}
	localOpts := Options{RepoPath: repo, Branch: "main"}
	writeTestCommit(t, ctx, localOpts, "local.txt", "local\n", "local snapshot")
	if tag, err := CreateImmutableTag(ctx, localOpts, "snapshot/conflict"); err != nil || tag != "snapshot/conflict" {
		t.Fatalf("local tag = %q, %v", tag, err)
	}
	oldTag, err := ResolveCommit(ctx, localOpts, "snapshot/conflict")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("dirty local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	peerOpts := Options{RepoPath: peer, Branch: "main"}
	writeTestCommit(t, ctx, peerOpts, "manifest.json", "remote update\n", "remote update")
	if err := Push(ctx, peerOpts); err != nil {
		t.Fatal(err)
	}
	if err := SyncForWrite(ctx, localOpts); err == nil || !strings.Contains(err.Error(), "restore local changes") {
		t.Fatalf("SyncForWrite error = %v", err)
	}
	newTag, err := ResolveCommit(ctx, localOpts, "snapshot/conflict")
	if err != nil {
		t.Fatal(err)
	}
	head, err := ResolveCommit(ctx, localOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if newTag == oldTag || newTag != head {
		t.Fatalf("tag after conflicted restore = %s, old %s, HEAD %s", newTag, oldTag, head)
	}
}

func TestPushSnapshotRebasesAndRetargetsTag(t *testing.T) {
	for _, tc := range []struct {
		name string
		push func(context.Context, Options, string) error
	}{
		{"configured branch", PushSnapshot},
		{"current branch", PushCurrentSnapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			remote := filepath.Join(dir, "remote.git")
			seed := filepath.Join(dir, "seed")
			publisher := filepath.Join(dir, "publisher")
			peer := filepath.Join(dir, "peer")
			if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
				t.Fatal(err)
			}
			seedOpts := Options{RepoPath: seed, Remote: remote, Branch: "main"}
			if err := EnsureRemote(ctx, seedOpts); err != nil {
				t.Fatal(err)
			}
			writeTestCommit(t, ctx, seedOpts, "manifest.json", "seed\n", "seed")
			if err := Push(ctx, seedOpts); err != nil {
				t.Fatal(err)
			}
			for _, clone := range []string{publisher, peer} {
				if err := run(ctx, "", "git", "clone", "--branch", "main", remote, clone); err != nil {
					t.Fatal(err)
				}
			}
			publisherOpts := Options{RepoPath: publisher, Branch: "main"}
			writeTestCommit(t, ctx, publisherOpts, "manifest.json", "publisher\n", "publisher snapshot")
			if tag, err := CreateImmutableTag(ctx, publisherOpts, "snapshot/race"); err != nil || tag != "snapshot/race" {
				t.Fatalf("publisher tag = %q, %v", tag, err)
			}
			peerOpts := Options{RepoPath: peer, Branch: "main"}
			writeTestCommit(t, ctx, peerOpts, "peer.txt", "peer\n", "peer update")
			if err := Push(ctx, peerOpts); err != nil {
				t.Fatal(err)
			}
			if err := tc.push(ctx, publisherOpts, "snapshot/race"); err != nil {
				t.Fatal(err)
			}
			head, err := ResolveCommit(ctx, publisherOpts, "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			tagged, err := ResolveCommit(ctx, publisherOpts, "snapshot/race")
			if err != nil {
				t.Fatal(err)
			}
			if tagged != head {
				t.Fatalf("snapshot tag = %s, want rebased HEAD %s", tagged, head)
			}
			remoteHead, err := ResolveCommit(ctx, Options{RepoPath: remote}, "refs/heads/main")
			if err != nil {
				t.Fatal(err)
			}
			remoteTag, err := ResolveCommit(ctx, Options{RepoPath: remote}, "refs/tags/snapshot/race")
			if err != nil {
				t.Fatal(err)
			}
			if remoteHead != head || remoteTag != head {
				t.Fatalf("remote branch/tag = %s/%s, want %s", remoteHead, remoteTag, head)
			}

		})
	}
}

func TestSyncCurrentForWritePreservesLegacyBranch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	repo := filepath.Join(dir, "share")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, "", "git", "clone", remote, seed); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, seed, "git", "checkout", "-B", "legacy"); err != nil {
		t.Fatal(err)
	}
	seedOpts := Options{RepoPath: seed, Branch: "legacy"}
	writeTestCommit(t, ctx, seedOpts, "manifest.json", "one\n", "archive: seed")
	if err := PushAtomic(ctx, seedOpts, "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, "", "git", "clone", "--branch", "legacy", remote, repo); err != nil {
		t.Fatal(err)
	}
	seedHead, err := ResolveCommit(ctx, seedOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, repo, "git", "tag", "--no-sign", "legacy"); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, seedOpts, "remote.txt", "remote\n", "archive: remote")
	if err := PushAtomic(ctx, seedOpts, "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := SyncCurrentForWrite(ctx, Options{RepoPath: repo, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "remote.txt")); err != nil {
		t.Fatalf("legacy branch did not sync: %v", err)
	}
	branch, err := output(ctx, repo, "git", "branch", "--show-current")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(branch) != "legacy" {
		t.Fatalf("branch = %q, want legacy", strings.TrimSpace(branch))
	}
	localOpts := Options{RepoPath: repo, Branch: "main"}
	if tagHead, err := ResolveCommit(ctx, localOpts, "refs/tags/legacy"); err != nil || tagHead != seedHead {
		t.Fatalf("legacy tag after sync = %q, %v, want %q", tagHead, err, seedHead)
	}
	writeTestCommit(t, ctx, localOpts, "local-snapshot.txt", "local\n", "archive: local snapshot")
	if tag, err := CreateImmutableTag(ctx, localOpts, "snapshot/legacy"); err != nil || tag != "snapshot/legacy" {
		t.Fatalf("legacy snapshot tag = %q, %v", tag, err)
	}
	writeTestCommit(t, ctx, seedOpts, "remote-two.txt", "remote two\n", "archive: remote two")
	if err := PushAtomic(ctx, seedOpts, "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := PushCurrentSnapshot(ctx, localOpts, "snapshot/legacy"); err != nil {
		t.Fatal(err)
	}
	localHead, err := ResolveCommit(ctx, localOpts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	remoteHead, err := ResolveCommit(ctx, Options{RepoPath: remote}, "refs/heads/legacy")
	if err != nil {
		t.Fatal(err)
	}
	remoteTag, err := ResolveCommit(ctx, Options{RepoPath: remote}, "refs/tags/snapshot/legacy")
	if err != nil {
		t.Fatal(err)
	}
	if remoteHead != localHead || remoteTag != localHead {
		t.Fatalf("legacy remote branch/tag = %s/%s, want %s", remoteHead, remoteTag, localHead)
	}
}

func TestCleanSQLiteSidecarsWalksPhysicalParent(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent traversal")
	}
	base := t.TempDir()
	selected := filepath.Join(base, "selected")
	child := filepath.Join(selected, "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{base, selected} {
		if err := os.WriteFile(filepath.Join(dir, "archive.db-wal"), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := link + "/.."
	removed, err := CleanSQLiteSidecars(root)
	if err != nil || removed != 1 {
		t.Fatalf("cleanup = %d, %v; want one removed sidecar", removed, err)
	}
	if _, err := os.Stat(filepath.Join(selected, "archive.db-wal")); !os.IsNotExist(err) {
		t.Fatalf("selected sidecar still exists: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(base, "archive.db-wal")); err != nil || string(data) != "fixture" {
		t.Fatalf("neighboring sidecar changed: %q, %v", data, err)
	}
	if err := os.Symlink(base, filepath.Join(selected, "terminal")); err != nil {
		t.Fatal(err)
	}
	terminal := root + "/terminal"
	if removed, err := CleanSQLiteSidecars(terminal); err != nil || removed != 0 {
		t.Fatalf("terminal symlink cleanup = %d, %v", removed, err)
	}
	if target, err := os.Readlink(terminal); err != nil || target != base {
		t.Fatalf("terminal symlink = %q, %v; want %q", target, err, base)
	}
	if data, err := os.ReadFile(filepath.Join(base, "archive.db-wal")); err != nil || string(data) != "fixture" {
		t.Fatalf("terminal symlink target changed: %q, %v", data, err)
	}
}

func TestCleanSQLiteSidecarsPreservesSelectedRoot(t *testing.T) {
	roots := []string{" share"}
	if runtime.GOOS != "windows" {
		roots = append(roots, "share ")
	}
	for _, root := range roots {
		t.Run(root, func(t *testing.T) {
			t.Chdir(t.TempDir())
			for _, dir := range []string{root, "share"} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "archive.db-wal"), []byte(dir), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			removed, err := CleanSQLiteSidecars(root)
			if err != nil || removed != 1 {
				t.Fatalf("cleanup = %d, %v; want one selected sidecar removed", removed, err)
			}
			if _, err := os.Stat(filepath.Join(root, "archive.db-wal")); !os.IsNotExist(err) {
				t.Errorf("selected sidecar still exists: %v", err)
			}
			data, err := os.ReadFile(filepath.Join("share", "archive.db-wal"))
			if err != nil || string(data) != "share" {
				t.Errorf("neighboring sidecar changed: %q, %v", data, err)
			}
		})
	}
}

func TestCleanSQLiteSidecars(t *testing.T) {
	dir := t.TempDir()
	files := []string{"archive.db", "archive.db-wal", "archive.db-shm", "notes.txt"}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := CleanSQLiteSidecars(dir)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	for _, file := range []string{"archive.db-wal", "archive.db-shm"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			t.Fatalf("%s should have been removed, err=%v", file, err)
		}
	}
	for _, file := range []string{"archive.db", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Fatalf("%s should remain: %v", file, err)
		}
	}
}

func TestListTreeFilesSkipsSubmodules(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	opts := Options{RepoPath: repo}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, opts, "archive: initial"); err != nil {
		t.Fatal(err)
	}
	head, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, repo, "git", "update-index", "--add", "--cacheinfo", "160000,"+head+",module"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, repo, "git", "-c", "commit.gpgsign=false", "-c", "user.name=crawlkit", "-c", "user.email=crawlkit@example.invalid", "commit", "-m", "add gitlink"); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"", "manifest.json", "module"} {
		files, err := ListTreeFiles(ctx, opts, "HEAD", root)
		if err != nil {
			t.Fatalf("list root %q: %v", root, err)
		}
		if root == "module" {
			if len(files) != 0 {
				t.Fatalf("gitlink returned as files: %#v", files)
			}
		} else if len(files) != 1 || files[0].Path != "manifest.json" || files[0].Size != 3 {
			t.Fatalf("files under %q = %#v", root, files)
		}
	}
}

func TestHistoryReadsAndTagsWithoutChangingCheckout(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	repo := filepath.Join(dir, "share")
	peer := filepath.Join(dir, "peer")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	opts := Options{RepoPath: repo, Remote: remote, Branch: "main"}
	if err := EnsureRemote(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "Meeting notes.md"), []byte("notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, opts, "archive: one"); err != nil || !committed {
		t.Fatalf("first commit = %v, %v", committed, err)
	}
	first, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if tag, err := CreateImmutableTag(ctx, opts, "snapshot/one"); err != nil || tag != "snapshot/one" {
		t.Fatalf("tag = %q, %v", tag, err)
	}
	if err := PushAtomic(ctx, opts, "HEAD:refs/heads/main", "refs/tags/snapshot/one"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, opts, "archive: two"); err != nil || !committed {
		t.Fatalf("second commit = %v, %v", committed, err)
	}
	second, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("second commit did not advance")
	}
	if err := Push(ctx, opts); err != nil {
		t.Fatal(err)
	}

	if err := run(ctx, "", "git", "clone", remote, peer); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, peer, "git", "checkout", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peer, "note.txt"), []byte("remote\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, peer, "git", "add", "note.txt"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, peer, "git", "-c", "commit.gpgsign=false", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-m", "remote"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, peer, "git", "push", "origin", "main"); err != nil {
		t.Fatal(err)
	}
	if err := Fetch(ctx, opts); err != nil {
		t.Fatal(err)
	}
	afterFetch, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if afterFetch != second {
		t.Fatalf("fetch changed checkout from %s to %s", second, afterFetch)
	}

	body, resolved, err := ReadFileAt(ctx, opts, "snapshot/one", "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "one\n" || resolved != first {
		t.Fatalf("historical file = %q at %s", body, resolved)
	}
	commits, err := CommitsChanging(ctx, opts, "manifest.json", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 || commits[0] != second || commits[1] != first {
		t.Fatalf("commits = %#v", commits)
	}
	tags, err := TagsAt(ctx, opts, first)
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 1 || tags[0] != "snapshot/one" {
		t.Fatalf("tags = %#v", tags)
	}
	files, err := ListTreeFiles(ctx, opts, first, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "Meeting notes.md" || files[0].Size != 6 || files[1].Path != "manifest.json" || files[1].Size != 4 {
		t.Fatalf("tree files = %#v", files)
	}
	if _, err := CreateImmutableTag(ctx, opts, "snapshot/one"); err == nil {
		t.Fatal("moving an immutable tag should fail")
	}
}

func TestHistoryValidationAndLocalFetch(t *testing.T) {
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "local")
	opts := Options{RepoPath: repo}
	if err := Fetch(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveCommit(ctx, opts, ""); err == nil || err.Error() != "git ref is required" {
		t.Fatalf("empty ref error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, opts, "archive: validation"); err != nil || !committed {
		t.Fatalf("validation commit = %v, %v", committed, err)
	}
	if _, _, err := ReadFileAt(ctx, opts, "HEAD", "../secret"); err == nil || err.Error() != `invalid git tree path "../secret"` {
		t.Fatalf("escaping tree path error = %v", err)
	}
	if _, err := CommitsChanging(ctx, opts, "manifest.json", 0); err == nil || err.Error() != "commit limit must be greater than zero" {
		t.Fatalf("zero history limit error = %v", err)
	}
	if _, err := CreateImmutableTag(ctx, opts, "bad tag"); err == nil || !strings.HasPrefix(err.Error(), `invalid snapshot tag "bad tag": `) {
		t.Fatalf("invalid tag error = %v", err)
	}
	if err := ValidateTag(ctx, opts, "bad tag"); err == nil || !strings.HasPrefix(err.Error(), `invalid snapshot tag "bad tag": `) {
		t.Fatalf("invalid tag validation error = %v", err)
	}
	if err := PushSnapshot(ctx, opts, "snapshot/good:refs/heads/release"); err == nil || !strings.HasPrefix(err.Error(), `invalid snapshot tag "snapshot/good:refs/heads/release": `) {
		t.Fatalf("snapshot refspec error = %v", err)
	}
	if err := PushCurrentSnapshot(ctx, opts, "snapshot/good:refs/heads/release"); err == nil || !strings.HasPrefix(err.Error(), `invalid snapshot tag "snapshot/good:refs/heads/release": `) {
		t.Fatalf("current snapshot refspec error = %v", err)
	}
	if err := ValidateTag(ctx, opts, ""); err != nil {
		t.Fatalf("empty optional tag: %v", err)
	}
	if got := ShortRef("123456789012345"); got != "123456789012" {
		t.Fatalf("short ref = %q", got)
	}
}

func TestHistoryPreservesWhitespacePaths(t *testing.T) {
	ctx := context.Background()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	names := []string{"note.txt", " note.txt"}
	if runtime.GOOS != "windows" {
		names = append(names, "note.txt ", " ")
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(opts.RepoPath, name), []byte("contents: "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if committed, err := Commit(ctx, opts, "archive: literal names"); err != nil || !committed {
		t.Fatalf("initial commit = %v, %v", committed, err)
	}
	first, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.RepoPath, "note.txt"), []byte("changed trimmed name"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, opts, "archive: trimmed name"); err != nil || !committed {
		t.Fatalf("second commit = %v, %v", committed, err)
	}
	for _, name := range names[1:] {
		t.Run(name, func(t *testing.T) {
			body, _, err := ReadFileAt(ctx, opts, "HEAD", name)
			if err != nil || string(body) != "contents: "+name {
				t.Errorf("read %q = %q, %v", name, body, err)
			}
			commits, err := CommitsChanging(ctx, opts, name, 10)
			if err != nil || len(commits) != 1 || commits[0] != first {
				t.Errorf("commits for %q = %v, %v; want initial commit only", name, commits, err)
			}
			files, err := ListTreeFiles(ctx, opts, "HEAD", name)
			if err != nil || len(files) != 1 || files[0].Path != name {
				t.Errorf("tree for %q = %v, %v", name, files, err)
			}
		})
	}
}

func TestCommitsChangingTreatsPathsLiterally(t *testing.T) {
	ctx := context.Background()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	names := []string{"notes[1].md", "notes1.md", "archives[1]/note.md", "archives1/note.md"}
	for _, name := range names {
		file := filepath.Join(opts.RepoPath, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if committed, err := Commit(ctx, opts, "archive: literal paths"); err != nil || !committed {
		t.Fatalf("initial commit = %v, %v", committed, err)
	}
	first, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"notes1.md", "archives1/note.md"} {
		if err := os.WriteFile(filepath.Join(opts.RepoPath, filepath.FromSlash(name)), []byte("unrelated change"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if committed, err := Commit(ctx, opts, "archive: unrelated paths"); err != nil || !committed {
		t.Fatalf("unrelated commit = %v, %v", committed, err)
	}
	for _, name := range []string{"notes[1].md", "archives[1]"} {
		t.Run(name, func(t *testing.T) {
			commits, err := CommitsChanging(ctx, opts, name, 10)
			if err != nil || len(commits) != 1 || commits[0] != first {
				t.Fatalf("commits for %q = %v, %v; want initial commit only", name, commits, err)
			}
		})
	}
}

func TestReadFileAtRequiresBlob(t *testing.T) {
	ctx := context.Background()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(opts.RepoPath, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	const contents = "missing-target"
	if err := os.WriteFile(filepath.Join(opts.RepoPath, "dir", "file"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, opts, "record tree"); err != nil {
		t.Fatal(err)
	}
	head, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := output(ctx, opts.RepoPath, "git", "rev-parse", "HEAD:dir/file")
	if err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, opts.RepoPath, "git", "update-index", "--add",
		"--cacheinfo", "120000,"+strings.TrimSpace(blob)+",link",
		"--cacheinfo", "160000,"+head+",module"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, opts.RepoPath, "git", "-c", "commit.gpgsign=false", "-c", "user.name=crawlkit",
		"-c", "user.email=crawlkit@example.invalid", "commit", "-m", "record links"); err != nil {
		t.Fatal(err)
	}
	commit, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"dir/file", "link"} {
		body, resolved, err := ReadFileAt(ctx, opts, "HEAD", path)
		if err != nil || resolved != commit || string(body) != contents {
			t.Errorf("read blob %q = %q at %q, %v", path, body, resolved, err)
		}
	}
	for _, path := range []string{"dir", "module"} {
		body, resolved, err := ReadFileAt(ctx, opts, "HEAD", path)
		if err == nil || body != nil || resolved != "" {
			t.Errorf("read non-blob %q = %q at %q, %v", path, body, resolved, err)
		}
	}
}

func TestReadFileAtWithGitTracing(t *testing.T) {
	ctx := context.Background()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	const contents = "binary\x00archive\xff\n"
	if err := os.WriteFile(filepath.Join(opts.RepoPath, "blob"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, opts, "archive: record blob"); err != nil {
		t.Fatal(err)
	}
	commit, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TRACE", "1")
	body, gotCommit, err := ReadFileAt(ctx, opts, "HEAD", "blob")
	if err != nil || gotCommit != commit || string(body) != contents {
		t.Fatalf("read at HEAD = %q, %q, %v", body, gotCommit, err)
	}
}

func TestListTreeFilesUsesLiteralRoot(t *testing.T) {
	ctx := context.Background()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.RepoPath, "neighbor"), []byte("only file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, opts, "record neighbor"); err != nil {
		t.Fatal(err)
	}
	files, err := ListTreeFiles(ctx, opts, "HEAD", "neighbor")
	if err != nil || len(files) != 1 || files[0].Path != "neighbor" {
		t.Fatalf("committed neighbor = %v, %v", files, err)
	}
	files, err = ListTreeFiles(ctx, opts, "HEAD", ":(top)neighbor")
	if err != nil || len(files) != 0 {
		t.Fatalf("literal root selected %v, %v", files, err)
	}
}

func TestMirrorUsesRequestedRepositoryFromGitHook(t *testing.T) {
	ctx := t.Context()
	target, caller := Options{RepoPath: t.TempDir()}, Options{RepoPath: t.TempDir()}
	for _, opts := range []Options{target, caller} {
		if err := EnsureRepo(ctx, opts); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(opts.RepoPath, "record"), []byte(filepath.Base(opts.RepoPath)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Commit(ctx, opts, "record fixture"); err != nil {
			t.Fatal(err)
		}
	}
	want, err := ResolveCommit(ctx, target, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	other, err := ResolveCommit(ctx, caller, "HEAD")
	if err != nil || want == other {
		t.Fatalf("fixture commits must be distinct: %s, %s, %v", want, other, err)
	}
	gitDir := filepath.Join(caller.RepoPath, ".git")
	t.Setenv("GIT_DIR", gitDir)
	t.Setenv("GIT_WORK_TREE", caller.RepoPath)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(gitDir, "index"))
	t.Setenv("GIT_COMMON_DIR", gitDir)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "crawlkit.hook-marker")
	t.Setenv("GIT_CONFIG_VALUE_0", "from hook")
	t.Chdir(target.RepoPath)
	ambient, err := ResolveCommit(ctx, Options{}, "HEAD")
	if err != nil || ambient != other {
		t.Fatalf("ambient HEAD = %s, want calling repository %s: %v", ambient, other, err)
	}
	got, err := ResolveCommit(ctx, target, "HEAD")
	if err != nil || got != want {
		t.Fatalf("resolved %s, want target %s: %v", got, want, err)
	}
	marker, err := output(ctx, target.RepoPath, "git", "config", "--null", "--get", "crawlkit.hook-marker")
	if err != nil || marker != "from hook\x00" {
		t.Fatalf("inherited Git config = %q, error %v", marker, err)
	}
	if _, err := CreateImmutableTag(ctx, target, "fixture-target"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		opts Options
		want bool
	}{{target, true}, {caller, false}} {
		tags, err := TagsAt(ctx, tc.opts, "HEAD")
		if err != nil || (len(tags) == 1 && tags[0] == "fixture-target") != tc.want {
			t.Fatalf("unexpected tags %v, error %v", tags, err)
		}
	}
}

func TestMirrorReadsReplacementHistoryInRequestedRepository(t *testing.T) {
	ctx := t.Context()
	opts := Options{RepoPath: t.TempDir()}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, contents := range []string{"original", "replacement"} {
		if err := os.WriteFile(filepath.Join(opts.RepoPath, "record"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Commit(ctx, opts, contents); err != nil {
			t.Fatal(err)
		}
		ref, err := ResolveCommit(ctx, opts, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	if err := run(ctx, opts.RepoPath, "git", "replace", refs[0], refs[1]); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	body, _, err := ReadFileAt(ctx, opts, refs[0], "record")
	if err != nil || string(body) != "replacement" {
		t.Fatalf("replacement contents = %q, error %v", body, err)
	}
}

func TestMirrorRepositoryVariableNames(t *testing.T) {
	if got := repositoryVariable("git_dir=fixture"); got != (runtime.GOOS == "windows") {
		t.Fatalf("lowercase repository variable filtered = %t", got)
	}
	for _, entry := range []string{"GIT_TRACE=1", "GIT_CONFIG_COUNT=0", "GIT_AUTHOR_NAME=fixture", "GIT_ASKPASS=fixture"} {
		if repositoryVariable(entry) {
			t.Fatalf("filtered ordinary configuration %q", entry)
		}
	}
}

func TestEnsureRepoResolvesParentAfterSymlink(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent traversal")
	}
	ctx := t.Context()
	for _, tc := range []struct {
		name                      string
		existing, clone, relative bool
	}{
		{"open-existing", true, true, false},
		{"clone-new", false, true, false},
		{"init-relative", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			t.Chdir(base)
			physical := filepath.Join(base, "physical")
			child := filepath.Join(physical, "child")
			if err := os.MkdirAll(child, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(base, "link")
			if err := os.Symlink(child, link); err != nil {
				t.Fatal(err)
			}
			lexical := filepath.Join(base, "nested", "archive")
			actual := filepath.Join(physical, "nested", "archive")
			opts := Options{RepoPath: link + "/../nested/archive"}
			if tc.relative {
				opts.RepoPath = "link/../nested/archive"
			}
			if tc.clone {
				opts.Remote = filepath.Join(base, "origin.git")
				if err := run(ctx, base, "git", "init", "--bare", opts.Remote); err != nil {
					t.Fatal(err)
				}
			}
			if tc.existing {
				if err := EnsureRepo(ctx, Options{RepoPath: actual}); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := EnsureRepo(ctx, Options{RepoPath: lexical, Branch: "untouched"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := EnsureRepo(ctx, opts); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(actual, ".git")); err != nil {
				t.Fatalf("selected physical repo: %v", err)
			}
			if tc.clone {
				origin, err := output(ctx, actual, "git", "remote", "get-url", "origin")
				if err != nil || strings.TrimSpace(origin) != opts.Remote {
					t.Fatalf("physical origin = %q, %v", origin, err)
				}
			}
			if tc.existing {
				if _, err := os.Stat(lexical); !os.IsNotExist(err) {
					t.Fatalf("unexpected lexical destination: %v", err)
				}
			} else {
				names, err := output(ctx, lexical, "git", "remote")
				branch, branchErr := output(ctx, lexical, "git", "symbolic-ref", "HEAD")
				if err != nil || names != "" || branchErr != nil || strings.TrimSpace(branch) != "refs/heads/untouched" {
					t.Fatalf("lexical repository changed: remotes %q, %v; branch %q, %v", names, err, branch, branchErr)
				}
			}
		})
	}
}

func TestEnsureRepoCreatesLiteralCloneDestinations(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent traversal")
	}
	for _, tc := range []struct {
		name, destination string
		clone             bool
	}{
		{"init-missing-parent", "missing/../-archive", false},
		{"clone-missing-parent", "missing/../-archive", true},
		{"clone-option-like-name", "-archive", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			opts := Options{RepoPath: tc.destination}
			if tc.clone {
				opts.Remote = "source.git"
				if err := run(t.Context(), ".", "git", "init", "--bare", opts.Remote); err != nil {
					t.Fatal(err)
				}
			}
			if err := EnsureRepo(t.Context(), opts); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(tc.destination + "/.git"); err != nil || !info.IsDir() {
				t.Fatalf("literal repository path %q: %v", tc.destination, err)
			}
		})
	}
}

func TestEnsureRepoRecognizesExistingRepoAfterCreatingTraversal(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent traversal")
	}
	t.Chdir(t.TempDir())
	ctx := t.Context()
	if err := EnsureRepo(ctx, Options{RepoPath: "archive", Branch: "topic"}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRepo(ctx, Options{RepoPath: "missing/../archive", Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat("missing/../archive/.git"); err != nil || !info.IsDir() {
		t.Fatalf("metadata through new parent = %v, %v", info, err)
	}
	branch, err := output(ctx, "archive", "git", "symbolic-ref", "HEAD")
	if err != nil || strings.TrimSpace(branch) != "refs/heads/topic" {
		t.Fatalf("existing checkout changed to %q: %v", branch, err)
	}
}

func TestEnsureRepoCloneIntoParentDirectory(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent traversal")
	}
	base := t.TempDir()
	child := filepath.Join(base, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)
	const remote = "origin.git"
	if err := run(t.Context(), ".", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	err := EnsureRepo(t.Context(), Options{RepoPath: "..", Remote: remote})
	var gitErr *exec.ExitError
	if !errors.As(err, &gitErr) {
		t.Fatalf("expected Git to reject the nonempty parent, got %v", err)
	}
}
