package mirror

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeTestCommit(t *testing.T, ctx context.Context, opts Options, name, contents, message string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(opts.RepoPath, name), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed, err := Commit(ctx, opts, message); err != nil || !committed {
		t.Fatalf("commit %q = %v, %v", message, committed, err)
	}
}

func TestPullCurrentExplicitRemotePreservesLocalHistory(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	if err := run(ctx, "", "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	seed := Options{RepoPath: filepath.Join(root, "seed"), Remote: remote, Branch: "main"}
	if err := EnsureRepo(ctx, seed); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, seed, "base", "base", "base")
	if err := Push(ctx, seed); err != nil {
		t.Fatal(err)
	}
	opts := Options{RepoPath: filepath.Join(root, "local"), Remote: remote, Branch: "main"}
	if err := PullCurrent(ctx, opts); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, seed, "remote", "new remote", "new remote")
	if err := Push(ctx, seed); err != nil {
		t.Fatal(err)
	}
	if err := PullCurrent(ctx, opts); err != nil {
		t.Fatalf("fast-forward: %v", err)
	}
	if _, err := os.Stat(filepath.Join(opts.RepoPath, "remote")); err != nil {
		t.Fatal("remote update not pulled")
	}
	writeTestCommit(t, ctx, opts, "local", "unpublished", "unpublished")
	before, err := output(ctx, opts.RepoPath, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := PullCurrent(ctx, opts); err != nil {
		t.Fatalf("ahead pull: %v", err)
	}
	after, err := output(ctx, opts.RepoPath, "git", "rev-parse", "HEAD")
	if err != nil || after != before {
		t.Fatalf("ahead HEAD changed: %q -> %q, %v", before, after, err)
	}
	writeTestCommit(t, ctx, seed, "diverged", "divergent remote", "divergent remote")
	if err := Push(ctx, seed); err != nil {
		t.Fatal(err)
	}
	if err := PullCurrent(ctx, opts); err == nil {
		t.Fatal("divergent pull should fail")
	}
	after, err = output(ctx, opts.RepoPath, "git", "rev-parse", "HEAD")
	if err != nil || after != before {
		t.Fatalf("divergent HEAD changed: %q -> %q, %v", before, after, err)
	}
	data, err := os.ReadFile(filepath.Join(opts.RepoPath, "local"))
	if err != nil || strings.TrimSpace(string(data)) != "unpublished" {
		t.Fatalf("local work lost: %q, %v", data, err)
	}
}

func TestPullStopsWhenBranchLookupFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git wrapper")
	}
	t.Setenv("CRAWLKIT_TEST_FAILED_REF", "")
	ctx := t.Context()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	if err := run(ctx, root, "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	seed := Options{RepoPath: filepath.Join(root, "seed")}
	if err := EnsureRepo(ctx, seed); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, seed, "data", "remote", "seed")
	if err := run(ctx, seed.RepoPath, "git", "push", remote, "HEAD:refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, remote, "git", "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "git-wrapper")
	script := `#!/bin/sh
case "$1" in
rev-parse|show-ref)
	for arg do
		if [ "$arg" = "$CRAWLKIT_TEST_FAILED_REF" ]; then exit 42; fi
	done
	;;
esac
exec git "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		call func(context.Context, Options) error
		ref  string
	}{
		{"pull", Pull, "refs/remotes/origin/main"},
		{"current-remote", PullCurrent, "refs/remotes/origin/main"},
		{"current-local", PullCurrent, "refs/heads/main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{RepoPath: filepath.Join(root, tc.name), Remote: remote, Git: wrapper}
			if err := run(ctx, root, "git", "clone", "--", remote, opts.RepoPath); err != nil {
				t.Fatal(err)
			}
			writeTestCommit(t, ctx, opts, "local", "unpublished", "local")
			before, err := ResolveCommit(ctx, opts, "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("CRAWLKIT_TEST_FAILED_REF", tc.ref)
			var failure *exec.ExitError
			if err := tc.call(ctx, opts); !errors.As(err, &failure) || failure.ExitCode() != 42 {
				t.Errorf("branch lookup error = %v, want exit 42", err)
			}
			if got, err := ResolveCommit(ctx, opts, "HEAD"); err != nil || got != before {
				t.Errorf("HEAD after failed lookup = %q, %v; want %q", got, err, before)
			}
		})
	}
}

func TestPullCurrentReportsTrackingLookupFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git wrapper")
	}
	ctx := t.Context()
	root := t.TempDir()
	remote := filepath.Join(root, "origin.git")
	if err := run(ctx, root, "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	opts := Options{RepoPath: filepath.Join(root, "local"), Branch: "private"}
	if err := EnsureRepo(ctx, opts); err != nil {
		t.Fatal(err)
	}
	writeTestCommit(t, ctx, opts, "local", "unpublished", "local")
	if err := run(ctx, opts.RepoPath, "git", "remote", "add", "origin", remote); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, opts.RepoPath, "git", "checkout", "-b", "other"); err != nil {
		t.Fatal(err)
	}
	opts.Git = filepath.Join(root, "git-wrapper")
	script := `#!/bin/sh
if [ "$1" = config ]; then
	for arg do
		if [ "$arg" != branch.private.remote ]; then continue; fi
		if [ -n "$CRAWLKIT_TEST_TRACKING_STARTED" ]; then
			: > "$CRAWLKIT_TEST_TRACKING_STARTED"
			exec sleep 30
		fi
		exit 42
	done
fi
exec git "$@"
`
	if err := os.WriteFile(opts.Git, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAWLKIT_TEST_TRACKING_STARTED", "")
	var failure *exec.ExitError
	if err := PullCurrent(ctx, opts); !errors.As(err, &failure) || failure.ExitCode() != 42 {
		t.Errorf("tracking lookup error = %v, want exit 42", err)
	}
	marker := filepath.Join(root, "started")
	t.Setenv("CRAWLKIT_TEST_TRACKING_STARTED", marker)
	checkLookupCancellation(t, marker, func(ctx context.Context) error { return PullCurrent(ctx, opts) })
	if branch, err := output(ctx, opts.RepoPath, "git", "symbolic-ref", "HEAD"); err != nil || strings.TrimSpace(branch) != "refs/heads/private" {
		t.Fatalf("branch after failed lookup = %q, %v", branch, err)
	}
}

func TestPullCurrentReadsTargetBranchTrackingConfig(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	remote := filepath.Join(root, "origin.git")
	if err := run(ctx, root, "git", "init", "--bare", remote); err != nil {
		t.Fatal(err)
	}
	for _, activeOn := range []string{"private", "other"} {
		t.Run(activeOn, func(t *testing.T) {
			opts := Options{RepoPath: filepath.Join(root, activeOn), Remote: remote, Branch: "private"}
			if err := EnsureRepo(ctx, opts); err != nil {
				t.Fatal(err)
			}
			writeTestCommit(t, ctx, opts, "local", "unpublished", "local")
			if err := run(ctx, opts.RepoPath, "git", "checkout", "-b", "other"); err != nil {
				t.Fatal(err)
			}
			included := filepath.Join(opts.RepoPath, ".git", "tracking.inc")
			if err := os.WriteFile(included, []byte("[branch \"private\"]\n\tremote = origin\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(ctx, opts.RepoPath, "git", "config", "includeIf.onbranch:"+activeOn+".path", "tracking.inc"); err != nil {
				t.Fatal(err)
			}
			err := PullCurrent(ctx, opts)
			if activeOn == "private" {
				if err == nil || !strings.Contains(err.Error(), "tracked remote branch origin/private is missing") {
					t.Fatalf("target branch tracking error = %v", err)
				}
			} else if err != nil {
				t.Fatalf("tracking from previous branch: %v", err)
			}
		})
	}
}
