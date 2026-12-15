package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

type Options struct {
	// RepoPath is a literal filesystem path; surrounding whitespace is preserved.
	RepoPath string
	Remote   string
	Branch   string
	Git      string
	// DirMode enforces repository-root permissions on POSIX filesystems when nonzero.
	DirMode os.FileMode
}

func EnsureRepo(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	if strings.TrimSpace(opts.RepoPath) == "" {
		return errors.New("repo path is required")
	}
	// Preserve the literal parent so the filesystem traverses symlinks before
	// "..". Create missing ancestors before deciding whether the repo exists.
	parent, _ := filepath.Split(opts.RepoPath)
	if parent != "" && (opts.Remote != "" || pathjoin.HasPOSIXParent(opts.RepoPath)) {
		if err := os.MkdirAll(parent, creationDirMode(opts)); err != nil {
			return fmt.Errorf("create repo parent: %w", err)
		}
	}
	if _, err := os.Stat(pathjoin.Under(opts.RepoPath, ".git")); err == nil {
		if opts.DirMode != 0 {
			if err := os.Chmod(opts.RepoPath, opts.DirMode); err != nil {
				return fmt.Errorf("secure repo path: %w", err)
			}
		}
		if opts.Remote != "" {
			return setOrigin(ctx, opts)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect repository metadata: %w", err)
	}
	if opts.Remote != "" {
		if err := run(ctx, ".", opts.Git, "clone", "--", opts.Remote, opts.RepoPath); err != nil {
			return err
		}
		if opts.DirMode != 0 {
			if err := os.Chmod(opts.RepoPath, opts.DirMode); err != nil {
				return fmt.Errorf("set repo permissions: %w", err)
			}
		}
		if opts.Branch != "" {
			remoteRef := "refs/remotes/origin/" + opts.Branch
			if _, err := output(ctx, opts.RepoPath, opts.Git, "rev-parse", "--verify", remoteRef); err == nil {
				return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch, "origin/"+opts.Branch)
			}
			return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch)
		}
		return nil
	}
	if err := os.MkdirAll(opts.RepoPath, creationDirMode(opts)); err != nil {
		return fmt.Errorf("create repo path: %w", err)
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "init"); err != nil {
		return err
	}
	if opts.DirMode != 0 {
		if err := os.Chmod(opts.RepoPath, opts.DirMode); err != nil {
			return fmt.Errorf("set repo permissions: %w", err)
		}
	}
	if opts.Branch != "" {
		return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch)
	}
	return nil
}

func EnsureRemote(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	if opts.Remote == "" {
		return errors.New("remote is required")
	}
	if err := EnsureRepo(ctx, opts); err != nil {
		return err
	}
	return setOrigin(ctx, opts)
}

func Pull(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	if opts.Remote == "" {
		return EnsureRepo(ctx, opts)
	}
	if err := EnsureRepo(ctx, opts); err != nil {
		return err
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "fetch", "--prune", "origin"); err != nil {
		return err
	}
	exists, err := refExists(ctx, opts, "refs/remotes/origin/"+opts.Branch)
	if err != nil {
		return err
	}
	if exists {
		return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch, "origin/"+opts.Branch)
	}
	return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch)
}

func PullCurrent(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	if err := EnsureRepo(ctx, opts); err != nil {
		return err
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "fetch", "--prune", "origin"); err != nil {
		return err
	}
	remoteExists, err := refExists(ctx, opts, "refs/remotes/origin/"+opts.Branch)
	if err != nil {
		return err
	}
	localExists, err := refExists(ctx, opts, "refs/heads/"+opts.Branch)
	if err != nil {
		return err
	}
	if !localExists && !remoteExists {
		return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch)
	}
	if !localExists {
		return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch, "origin/"+opts.Branch)
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "checkout", opts.Branch); err != nil {
		return err
	}
	if !remoteExists {
		trackedRemote, err := output(ctx, opts.RepoPath, opts.Git, "config", "--null", "--get", "branch."+opts.Branch+".remote")
		if err != nil {
			// git config --get returns status 1 for a missing key.
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 {
				return nil
			}
			return fmt.Errorf("read tracking remote: %w\n%s", err, strings.TrimSpace(trackedRemote))
		}
		if trackedRemote == "origin\x00" {
			return fmt.Errorf("tracked remote branch origin/%s is missing", opts.Branch)
		}
		return nil
	}
	return run(ctx, opts.RepoPath, opts.Git, "pull", "--ff-only", "origin", opts.Branch)
}

// SyncForWrite updates the archive branch while preserving local commits from a
// previous failed push. Repositories without an origin or remote branch remain
// local-only.
func SyncForWrite(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	if err := EnsureRepo(ctx, opts); err != nil {
		return err
	}
	return syncBranchForWrite(ctx, opts)
}

// SyncCurrentForWrite rebases the checked-out branch, preserving repositories
// created before a caller standardized its default branch name.
func SyncCurrentForWrite(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	if err := EnsureRepo(ctx, opts); err != nil {
		return err
	}
	ref, err := output(ctx, opts.RepoPath, opts.Git, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return fmt.Errorf("resolve current git branch: %w", err)
	}
	branch, ok := strings.CutPrefix(strings.TrimRight(ref, "\r\n"), "refs/heads/")
	if !ok || branch == "" {
		return errors.New("HEAD does not name a local git branch")
	}
	opts.Branch = branch
	return syncBranchForWrite(ctx, opts)
}

// Git ref and remote names may contain Unicode whitespace. Only split record terminators.
func gitNames(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\r' || r == '\n' })
}

// Git 2.43 added a distinct exit status for a missing exact ref.
func refExists(ctx context.Context, opts Options, ref string) (bool, error) {
	out, err := output(ctx, opts.RepoPath, opts.Git, "show-ref", "--exists", ref)
	if err == nil {
		// --exists also accepts dangling symbolic refs and missing objects.
		err = run(ctx, opts.RepoPath, opts.Git, "show-ref", "--verify", "--quiet", ref)
		return err == nil, err
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 2:
			return false, nil
		case 1:
			if blocked, probeErr := hasRefPrefix(ctx, opts, ref); blocked || probeErr != nil {
				return false, probeErr
			}
		case 129: // Git's usage status for an unsupported option.
			return legacyRefExists(ctx, opts, ref)
		}
	}
	return false, fmt.Errorf("resolve git ref %s: %w\n%s", redactGitURLs(ref), err, strings.TrimSpace(out))
}

// A valid ref and one of its descendants cannot coexist. Some files-backend
// lookups report ENOTDIR for a descendant of a loose branch.
func hasRefPrefix(ctx context.Context, opts Options, ref string) (bool, error) {
	for {
		end := strings.LastIndexByte(ref, '/')
		if end < 0 {
			return false, nil
		}
		ref = ref[:end]
		if !strings.Contains(ref, "/") {
			return false, nil
		}
		out, err := output(ctx, opts.RepoPath, opts.Git, "show-ref", "--verify", "--quiet", ref)
		if err == nil {
			return true, nil
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return false, fmt.Errorf("resolve git ref prefix %s: %w\n%s", redactGitURLs(ref), err, strings.TrimSpace(out))
		}
	}
}

// Older Git uses the files backend. Its exact lookup checks packed refs, but
// reports both a missing and an unreadable loose ref with status 1.
func legacyRefExists(ctx context.Context, opts Options, ref string) (bool, error) {
	if err := run(ctx, opts.RepoPath, opts.Git, "check-ref-format", ref); err != nil {
		return false, err
	}
	out, err := output(ctx, opts.RepoPath, opts.Git, "show-ref", "--verify", "--quiet", ref)
	if canceled := ctx.Err(); canceled != nil {
		return false, canceled
	}
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return false, fmt.Errorf("resolve git ref %s: %w\n%s", redactGitURLs(ref), err, strings.TrimSpace(out))
	}
	loose, pathErr := output(ctx, opts.RepoPath, opts.Git, "rev-parse", "--git-path", ref)
	if pathErr != nil {
		return false, fmt.Errorf("locate git ref %s: %w\n%s", redactGitURLs(ref), pathErr, strings.TrimSpace(loose))
	}
	path := strings.TrimRight(loose, "\r\n")
	if !filepath.IsAbs(path) {
		path = pathjoin.Under(opts.RepoPath, path)
	}
	info, statErr := os.Lstat(path)
	if os.IsNotExist(statErr) || (statErr == nil && info.IsDir()) {
		return false, ctx.Err()
	}
	if errors.Is(statErr, syscall.ENOTDIR) {
		if blocked, probeErr := hasRefPrefix(ctx, opts, ref); blocked || probeErr != nil {
			return false, probeErr
		}
	}
	if statErr != nil {
		return false, statErr
	}
	return false, fmt.Errorf("cannot read existing git ref %s: %w", redactGitURLs(ref), err)
}

func syncBranchForWrite(ctx context.Context, opts Options) error {
	remotes, err := output(ctx, opts.RepoPath, opts.Git, "remote")
	if err != nil {
		return fmt.Errorf("list git remotes: %w", err)
	}
	if !slices.Contains(gitNames(remotes), "origin") {
		return nil
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "fetch", "--prune", "--tags", "origin"); err != nil {
		return err
	}
	remoteRef := "refs/remotes/origin/" + opts.Branch
	remoteExists, err := refExists(ctx, opts, remoteRef)
	if err != nil || !remoteExists {
		return err
	}
	localRef := "refs/heads/" + opts.Branch
	localExists, err := refExists(ctx, opts, localRef)
	if err != nil {
		return err
	}
	if !localExists {
		return run(ctx, opts.RepoPath, opts.Git, "checkout", "-B", opts.Branch, "origin/"+opts.Branch)
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "checkout", opts.Branch); err != nil {
		return err
	}
	tagMoves, oldCommits, err := localOnlyTags(ctx, opts, remoteRef, localRef)
	if err != nil {
		return err
	}
	stashed, err := stashLocalChanges(ctx, opts)
	if err != nil {
		return err
	}
	if err := run(ctx, opts.RepoPath, opts.Git,
		"-c", "commit.gpgsign=false",
		"-c", "user.name=crawlkit",
		"-c", "user.email=crawlkit@example.invalid",
		"rebase", "--reapply-cherry-picks", "--empty=keep", "origin/"+opts.Branch,
	); err != nil {
		if stashed {
			return fmt.Errorf("rebase archive branch (local changes remain in git stash): %w", err)
		}
		return err
	}
	var syncErr error
	if len(tagMoves) > 0 {
		newCommits, err := localCommits(ctx, opts, remoteRef, localRef)
		if err != nil {
			syncErr = err
		} else if len(newCommits) != len(oldCommits) {
			syncErr = fmt.Errorf("archive rebase changed local commit count from %d to %d; snapshot tags were not moved", len(oldCommits), len(newCommits))
		} else {
			for _, move := range tagMoves {
				if err := run(ctx, opts.RepoPath, opts.Git, "update-ref", "refs/tags/"+move.tag, newCommits[move.commitIndex], move.oldCommit); err != nil {
					syncErr = fmt.Errorf("retarget local snapshot tag %q after rebase: %w", move.tag, err)
					break
				}
			}
		}
	}
	if stashed {
		if err := run(ctx, opts.RepoPath, opts.Git, "stash", "pop", "--index"); err != nil {
			syncErr = errors.Join(syncErr, fmt.Errorf("restore local changes after archive rebase: %w", err))
		}
	}
	return syncErr
}

func stashLocalChanges(ctx context.Context, opts Options) (bool, error) {
	status, err := output(ctx, opts.RepoPath, opts.Git, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return false, fmt.Errorf("inspect local mirror changes: %w", err)
	}
	if strings.TrimSpace(status) == "" {
		return false, nil
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "stash", "push", "--include-untracked", "--message", "crawlkit mirror sync"); err != nil {
		return false, fmt.Errorf("stash local mirror changes: %w", err)
	}
	return true, nil
}

type tagMove struct {
	tag         string
	oldCommit   string
	commitIndex int
}

func localCommits(ctx context.Context, opts Options, remoteRef, localRef string) ([]string, error) {
	raw, err := output(ctx, opts.RepoPath, opts.Git, "rev-list", "--reverse", remoteRef+".."+localRef)
	if err != nil {
		return nil, fmt.Errorf("list local archive commits: %w", err)
	}
	return strings.Fields(raw), nil
}

func localOnlyTags(ctx context.Context, opts Options, remoteRef, localRef string) ([]tagMove, []string, error) {
	commits, err := localCommits(ctx, opts, remoteRef, localRef)
	if err != nil {
		return nil, nil, err
	}
	var moves []tagMove
	for index, commit := range commits {
		tags, err := tagsAtCommit(ctx, opts, commit)
		if err != nil {
			return nil, nil, fmt.Errorf("list local snapshot tags at %s: %w", ShortRef(commit), err)
		}
		for _, tag := range tags {
			fullRef := "refs/tags/" + tag
			objectType, err := output(ctx, opts.RepoPath, opts.Git, "cat-file", "-t", fullRef)
			if err != nil {
				return nil, nil, fmt.Errorf("inspect snapshot tag %q: %w", tag, err)
			}
			if strings.TrimSpace(objectType) != "commit" {
				return nil, nil, fmt.Errorf("annotated local tag %q prevents archive rebase", tag)
			}
			remoteTag, err := output(ctx, opts.RepoPath, opts.Git, "ls-remote", "--tags", "origin", fullRef)
			if err != nil {
				return nil, nil, fmt.Errorf("check remote snapshot tag %q: %w", tag, err)
			}
			if strings.TrimSpace(remoteTag) != "" {
				return nil, nil, fmt.Errorf("published snapshot tag %q prevents archive rebase", tag)
			}
			moves = append(moves, tagMove{tag: tag, oldCommit: commit, commitIndex: index})
		}
	}
	return moves, commits, nil
}

func Commit(ctx context.Context, opts Options, message string) (bool, error) {
	return CommitPaths(ctx, opts, message, []string{"."})
}

// CommitPaths commits selected files or directories without Git pathspec expansion.
// Paths preserve whitespace and must stay relative to the repository.
func CommitPaths(ctx context.Context, opts Options, message string, paths []string) (bool, error) {
	opts = normalize(opts)
	if message == "" {
		message = "archive: update snapshot"
	}
	pathspecs, err := cleanPathspecs(paths)
	if err != nil {
		return false, err
	}
	if len(pathspecs) == 0 {
		return false, nil
	}
	args := append([]string{"--literal-pathspecs", "add", "--"}, pathspecs...)
	if err := run(ctx, opts.RepoPath, opts.Git, args...); err != nil {
		return false, err
	}
	staged, err := staged(ctx, opts, pathspecs)
	if err != nil {
		return false, err
	}
	if !staged {
		return false, nil
	}
	commitArgs := []string{
		"--literal-pathspecs",
		"-c", "commit.gpgsign=false",
		"-c", "user.name=crawlkit",
		"-c", "user.email=crawlkit@example.invalid",
		"commit", "-m", message,
		"--",
	}
	commitArgs = append(commitArgs, pathspecs...)
	if err := run(ctx, opts.RepoPath, opts.Git, commitArgs...); err != nil {
		return false, err
	}
	return true, nil
}

func Push(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	out, err := output(ctx, opts.RepoPath, opts.Git, "push", "-u", "origin", opts.Branch)
	if err == nil {
		return nil
	}
	if !isNonFastForward(out) {
		return fmt.Errorf("git push: %w\n%s", err, strings.TrimSpace(out))
	}
	if pullErr := run(ctx, opts.RepoPath, opts.Git, "pull", "--rebase", "--autostash", "origin", opts.Branch); pullErr != nil {
		return fmt.Errorf("rebase before push retry: %w", pullErr)
	}
	return run(ctx, opts.RepoPath, opts.Git, "push", "-u", "origin", opts.Branch)
}

func Dirty(ctx context.Context, opts Options) (bool, error) {
	opts = normalize(opts)
	out, err := output(ctx, opts.RepoPath, opts.Git, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// CleanSQLiteSidecars removes SQLite sidecars beneath the literal root path.
func CleanSQLiteSidecars(rootDir string) (int, error) {
	if strings.TrimSpace(rootDir) == "" {
		return 0, errors.New("root dir is required")
	}
	// WalkDir joins child names lexically. Resolve a selected directory
	// before descending, while preserving WalkDir's terminal symlink behavior.
	if pathjoin.HasPOSIXParent(rootDir) {
		info, err := os.Lstat(rootDir)
		if err != nil {
			return 0, fmt.Errorf("clean sqlite sidecars: %w", err)
		}
		if info.IsDir() {
			rootDir, err = pathjoin.ResolveDir(rootDir)
			if err != nil {
				return 0, fmt.Errorf("clean sqlite sidecars: %w", err)
			}
		}
	}
	count := 0
	err := filepath.WalkDir(rootDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !isSQLiteSidecar(path) {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove sqlite sidecar %s: %w", path, err)
		}
		count++
		return nil
	})
	if err != nil {
		return count, fmt.Errorf("clean sqlite sidecars: %w", err)
	}
	return count, nil
}

func normalize(opts Options) Options {
	opts.Remote = strings.TrimSpace(opts.Remote)
	opts.Branch = strings.TrimSpace(opts.Branch)
	opts.Git = strings.TrimSpace(opts.Git)
	if opts.Branch == "" {
		opts.Branch = "main"
	}
	if opts.Git == "" {
		opts.Git = "git"
	}
	return opts
}

func creationDirMode(opts Options) os.FileMode {
	if opts.DirMode != 0 {
		return opts.DirMode
	}
	return 0o755
}

func setOrigin(ctx context.Context, opts Options) error {
	current, err := output(ctx, opts.RepoPath, opts.Git, "remote", "get-url", "origin")
	if err != nil {
		return run(ctx, opts.RepoPath, opts.Git, "remote", "add", "origin", opts.Remote)
	}
	if strings.TrimSpace(current) == opts.Remote {
		return nil
	}
	return run(ctx, opts.RepoPath, opts.Git, "remote", "set-url", "origin", opts.Remote)
}

func cleanPathspecs(paths []string) ([]string, error) {
	var out []string
	for _, path := range paths {
		if path == "" {
			continue
		}
		if filepath.IsAbs(path) {
			return nil, fmt.Errorf("commit path %q must be relative", path)
		}
		clean := filepath.Clean(path)
		if clean == "." {
			out = append(out, ".")
			continue
		}
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("commit path %q must stay inside the repo", path)
		}
		out = append(out, filepath.ToSlash(clean))
	}
	return out, nil
}

func staged(ctx context.Context, opts Options, pathspecs []string) (bool, error) {
	opts = normalize(opts)
	args := []string{"--literal-pathspecs", "diff", "--cached", "--quiet", "--"}
	args = append(args, pathspecs...)
	out, err := output(ctx, opts.RepoPath, opts.Git, args...)
	if err == nil {
		return false, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return true, nil
	}
	return false, fmt.Errorf("git diff --cached --quiet -- %s: %w\n%s", strings.Join(pathspecs, " "), err, strings.TrimSpace(out))
}

func isSQLiteSidecar(path string) bool {
	name := filepath.Base(path)
	return strings.HasSuffix(name, ".db-wal") ||
		strings.HasSuffix(name, ".db-shm") ||
		strings.HasSuffix(name, ".sqlite-wal") ||
		strings.HasSuffix(name, ".sqlite-shm") ||
		strings.HasSuffix(name, ".sqlite3-wal") ||
		strings.HasSuffix(name, ".sqlite3-shm")
}

func run(ctx context.Context, dir, git string, args ...string) error {
	out, err := output(ctx, dir, git, args...)
	if err != nil {
		return fmt.Errorf("%s %s: %w\n%s", git, redactGitURLs(strings.Join(args, " ")), err, strings.TrimSpace(out))
	}
	return nil
}

// Git hooks export repository paths and revision overrides. Drop these when
// addressing a specific mirror, keeping ordinary configuration and credentials.
func repositoryVariable(entry string) bool {
	name, _, _ := strings.Cut(entry, "=")
	if runtime.GOOS == "windows" {
		name = strings.ToUpper(name)
	}
	switch name {
	case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE",
		"GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_QUARANTINE_PATH", "GIT_SHALLOW_FILE", "GIT_GRAFT_FILE",
		"GIT_NAMESPACE", "GIT_PREFIX", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE":
		return true
	}
	return false
}

func output(ctx context.Context, dir, git string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, git, args...)
	if dir != "" {
		cmd.Dir = dir
		cmd.Env = slices.DeleteFunc(cmd.Environ(), repositoryVariable)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if canceled := ctx.Err(); canceled != nil {
			err = canceled
		}
		return redactGitURLs(string(out) + "\n" + stderr.String()), err
	}
	return string(out), nil
}

var gitURLPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]+`)

func redactGitURLs(text string) string {
	return gitURLPattern.ReplaceAllStringFunc(text, func(raw string) string {
		parsed, err := url.Parse(raw)
		if err == nil {
			if parsed.User == nil {
				return raw
			}
			parsed.User = url.User("REDACTED")
			return parsed.String()
		}
		// Git also reports malformed URLs; invalid escapes must not bypass
		// userinfo redaction in an otherwise recognizable authority.
		scheme, rest, ok := strings.Cut(raw, "://")
		if !ok {
			return raw
		}
		authority := rest
		if end := strings.IndexAny(rest, "/?#"); end >= 0 {
			authority = rest[:end]
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			return scheme + "://REDACTED@" + rest[at+1:]
		}
		return raw
	})
}

func isNonFastForward(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "non-fast-forward") ||
		strings.Contains(lower, "fetch first")
}
