package mirror

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type TreeFile struct {
	Path   string `json:"path"`
	Object string `json:"object"`
	Size   int64  `json:"size"`
}

// Fetch updates remote refs and tags without changing the current checkout.
func Fetch(ctx context.Context, opts Options) error {
	opts = normalize(opts)
	if err := EnsureRepo(ctx, opts); err != nil {
		return err
	}
	remotes, err := output(ctx, opts.RepoPath, opts.Git, "remote")
	if err != nil {
		return fmt.Errorf("list git remotes: %w", err)
	}
	if !slices.Contains(strings.Fields(remotes), "origin") {
		return nil
	}
	return run(ctx, opts.RepoPath, opts.Git, "fetch", "--prune", "--tags", "origin")
}

func ResolveCommit(ctx context.Context, opts Options, ref string) (string, error) {
	opts = normalize(opts)
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("git ref is required")
	}
	out, err := output(ctx, opts.RepoPath, opts.Git, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve git ref %q: %w\n%s", ref, err, strings.TrimSpace(out))
	}
	commit := strings.TrimSpace(out)
	if commit == "" {
		return "", fmt.Errorf("git ref %q resolved to an empty commit", ref)
	}
	return commit, nil
}

func ReadFileAt(ctx context.Context, opts Options, ref, filePath string) ([]byte, string, error) {
	opts = normalize(opts)
	commit, err := ResolveCommit(ctx, opts, ref)
	if err != nil {
		return nil, "", err
	}
	clean, err := cleanTreePath(filePath)
	if err != nil {
		return nil, "", err
	}
	out, err := output(ctx, opts.RepoPath, opts.Git, "show", commit+":"+clean)
	if err != nil {
		return nil, "", fmt.Errorf("read %s at %s: %w\n%s", clean, ShortRef(commit), err, strings.TrimSpace(out))
	}
	return []byte(out), commit, nil
}

// CommitsChanging lists commits for a literal file or directory path, not a Git pathspec pattern.
func CommitsChanging(ctx context.Context, opts Options, filePath string, limit int) ([]string, error) {
	opts = normalize(opts)
	clean, err := cleanTreePath(filePath)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, errors.New("commit limit must be greater than zero")
	}
	out, err := output(ctx, opts.RepoPath, opts.Git, "--literal-pathspecs", "log", "--all", "--format=%H", "-n", strconv.Itoa(limit), "--", clean)
	if err != nil {
		return nil, fmt.Errorf("list commits changing %s: %w\n%s", clean, err, strings.TrimSpace(out))
	}
	return strings.Fields(out), nil
}

func TagsAt(ctx context.Context, opts Options, ref string) ([]string, error) {
	opts = normalize(opts)
	commit, err := ResolveCommit(ctx, opts, ref)
	if err != nil {
		return nil, err
	}
	return tagsAtCommit(ctx, opts, commit)
}

func tagsAtCommit(ctx context.Context, opts Options, commit string) ([]string, error) {
	out, err := output(ctx, opts.RepoPath, opts.Git, "for-each-ref", "--points-at", commit, "--format=%(refname:strip=2)", "refs/tags/")
	if err != nil {
		return nil, fmt.Errorf("list tags at %s: %w\n%s", ShortRef(commit), err, strings.TrimSpace(out))
	}
	// Git ref names may contain Unicode whitespace. Only split record terminators.
	tags := strings.FieldsFunc(out, func(r rune) bool { return r == '\r' || r == '\n' })
	sort.Strings(tags)
	return tags, nil
}

func CreateImmutableTag(ctx context.Context, opts Options, tag string) (string, error) {
	opts = normalize(opts)
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return "", nil
	}
	if err := ValidateTag(ctx, opts, tag); err != nil {
		return "", err
	}
	fullRef := "refs/tags/" + tag
	head, err := ResolveCommit(ctx, opts, "HEAD")
	if err != nil {
		return "", err
	}
	existing, existingErr := ResolveCommit(ctx, opts, fullRef)
	if existingErr == nil {
		if existing != head {
			return "", fmt.Errorf("snapshot tag %q already points to %s", tag, ShortRef(existing))
		}
		return tag, nil
	}
	// An empty expected old value requires the ref to be absent, even if it
	// points to a non-commit object or appeared after the lookup above.
	if err := run(ctx, opts.RepoPath, opts.Git, "update-ref", fullRef, head, ""); err != nil {
		return "", err
	}
	return tag, nil
}

// ValidateTag checks a proposed tag without changing repository refs.
func ValidateTag(ctx context.Context, opts Options, tag string) error {
	opts = normalize(opts)
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil
	}
	if err := run(ctx, opts.RepoPath, opts.Git, "check-ref-format", "refs/tags/"+tag); err != nil {
		return fmt.Errorf("invalid snapshot tag %q: %w", tag, err)
	}
	return nil
}

func PushAtomic(ctx context.Context, opts Options, refs ...string) error {
	opts = normalize(opts)
	out, err := pushAtomic(ctx, opts, refs...)
	if err != nil {
		return fmt.Errorf("atomic git push: %w\n%s", err, strings.TrimSpace(out))
	}
	return nil
}

// PushSnapshot atomically pushes the archive branch and an immutable snapshot
// tag, rebasing and retargeting unpublished tags before one retry when needed.
func PushSnapshot(ctx context.Context, opts Options, tag string) error {
	opts = normalize(opts)
	return pushSnapshot(ctx, opts, tag, "HEAD:refs/heads/"+opts.Branch, "snapshot", SyncForWrite)
}

// PushCurrentSnapshot atomically pushes the checked-out archive branch and an
// immutable snapshot tag, preserving legacy branch names during one retry.
func PushCurrentSnapshot(ctx context.Context, opts Options, tag string) error {
	return pushSnapshot(ctx, normalize(opts), tag, "HEAD", "current snapshot", SyncCurrentForWrite)
}

func pushSnapshot(ctx context.Context, opts Options, tag, branchRef, description string, syncForWrite func(context.Context, Options) error) error {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return errors.New("snapshot tag is required")
	}
	if err := ValidateTag(ctx, opts, tag); err != nil {
		return err
	}
	refs := []string{branchRef, "refs/tags/" + tag}
	out, err := pushAtomic(ctx, opts, refs...)
	if err == nil {
		return nil
	}
	if !isNonFastForward(out) {
		return fmt.Errorf("atomic %s push: %w\n%s", description, err, strings.TrimSpace(out))
	}
	if syncErr := syncForWrite(ctx, opts); syncErr != nil {
		return fmt.Errorf("sync before atomic %s push retry: %w", description, syncErr)
	}
	out, err = pushAtomic(ctx, opts, refs...)
	if err != nil {
		return fmt.Errorf("atomic %s push retry: %w\n%s", description, err, strings.TrimSpace(out))
	}
	return nil
}

func pushAtomic(ctx context.Context, opts Options, refs ...string) (string, error) {
	args := []string{"push", "--atomic", "-u", "origin"}
	if len(refs) == 0 {
		refs = []string{"HEAD:refs/heads/" + opts.Branch}
	}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		args = append(args, ref)
	}
	if len(args) == 4 {
		return "", errors.New("at least one git ref is required")
	}
	return output(ctx, opts.RepoPath, opts.Git, args...)
}

// ListTreeFiles lists blob entries, including symlinks, and skips submodule gitlinks.
func ListTreeFiles(ctx context.Context, opts Options, ref, root string) ([]TreeFile, error) {
	opts = normalize(opts)
	commit, err := ResolveCommit(ctx, opts, ref)
	if err != nil {
		return nil, err
	}
	args := []string{"--literal-pathspecs", "ls-tree", "-r", "-l", "-z", commit}
	if root != "" {
		clean, err := cleanTreePath(root)
		if err != nil {
			return nil, err
		}
		args = append(args, "--", clean)
	}
	out, err := output(ctx, opts.RepoPath, opts.Git, args...)
	if err != nil {
		return nil, fmt.Errorf("list tree at %s: %w\n%s", ShortRef(commit), err, strings.TrimSpace(out))
	}
	var files []TreeFile
	for record := range strings.SplitSeq(out, "\x00") {
		metadata, filePath, ok := strings.Cut(record, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(metadata)
		if len(fields) != 4 {
			return nil, fmt.Errorf("parse git tree record %q", metadata)
		}
		if fields[1] != "blob" {
			continue
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse git tree size %q: %w", fields[3], err)
		}
		files = append(files, TreeFile{Path: filePath, Object: fields[2], Size: size})
	}
	return files, nil
}

func ShortRef(ref string) string {
	if len(ref) > 12 {
		return ref[:12]
	}
	return ref
}

func cleanTreePath(value string) (string, error) {
	// Whitespace is part of a Git tree filename, including a whitespace-only name.
	clean := path.Clean(value)
	if clean == "." || clean == ".." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") || strings.ContainsRune(clean, '\x00') {
		return "", fmt.Errorf("invalid git tree path %q", value)
	}
	return clean, nil
}
