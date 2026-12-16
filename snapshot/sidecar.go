package snapshot

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

type SidecarTreeOptions struct {
	SourceDir string
	RootDir   string
	// TargetDir is a lexically normalized path relative to the pack root.
	TargetDir string
	Kind      string
	Include   func(relativePath string) bool
	Prune     func(relativePath string) bool
}

// SyncSidecarTree atomically copies a managed directory tree into a snapshot,
// fingerprints every regular file, and removes stale files under TargetDir.
func SyncSidecarTree(ctx context.Context, opts SidecarTreeOptions) ([]Sidecar, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.SourceDir == "" || opts.RootDir == "" {
		return nil, errors.New("sidecar source and snapshot root are required")
	}
	if filepath.Separator == '\\' {
		// Win32 can alias trailing spaces and dots to a different tree.
		for _, path := range []string{opts.SourceDir, opts.RootDir, opts.TargetDir} {
			for _, component := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
				if component != "." && component != ".." && strings.TrimRight(component, " .") != component {
					return nil, fmt.Errorf("sidecar directory component has ambiguous trailing spaces or dots on Windows: %q", component)
				}
			}
		}
	}
	targetRel, err := cleanRelativeDir(opts.TargetDir)
	if err != nil {
		return nil, err
	}
	targetRoot := pathjoin.Under(opts.RootDir, filepath.FromSlash(targetRel))
	sourceRoot, err := physicalSidecarDir(opts.SourceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve sidecar source: %w", err)
	}
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create sidecar target: %w", err)
	}
	targetRoot, err = physicalSidecarDir(targetRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve sidecar target: %w", err)
	}
	overlap, err := pathsOverlap(sourceRoot, targetRoot, os.Lstat)
	if err != nil {
		return nil, fmt.Errorf("compare sidecar directories: %w", err)
	}
	if overlap {
		return nil, fmt.Errorf("sidecar source and target trees overlap: %s and %s", sourceRoot, targetRoot)
	}
	target, err := os.OpenRoot(targetRoot)
	if err != nil {
		return nil, fmt.Errorf("open sidecar target: %w", err)
	}
	defer target.Close()
	keep := map[string]struct{}{}
	var sidecars []Sidecar
	err = filepath.WalkDir(sourceRoot, func(sourcePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if sourcePath == sourceRoot || entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("sidecar source symlink is not allowed: %s", sourcePath)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("sidecar source is not a regular file: %s", sourcePath)
		}
		rel, err := filepath.Rel(sourceRoot, sourcePath)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if selected, err := selectSidecar(ctx, opts.Include, rel); err != nil || !selected {
			return err
		}
		size, hash, err := copyFingerprintFile(ctx, sourcePath, target, filepath.FromSlash(rel))
		if err != nil {
			return err
		}
		keepRel, err := sidecarOnDiskRel(target.FS(), rel)
		if err != nil {
			return err
		}
		manifestPath := filepath.ToSlash(filepath.Join(targetRel, rel))
		keep[keepRel] = struct{}{}
		sidecars = append(sidecars, Sidecar{Name: rel, Path: manifestPath, Kind: opts.Kind, Size: size, SHA256: hash})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := pruneSidecarTree(ctx, target, keep, opts.Prune); err != nil {
		return nil, err
	}
	sort.Slice(sidecars, func(i, j int) bool { return sidecars[i].Path < sidecars[j].Path })
	return sidecars, nil
}

// Check the supplied spelling before binding the tree to its physical path.
// On POSIX, filepath.Abs would clean parent components before following links.
func physicalSidecarDir(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", path)
	}
	if filepath.Separator == '/' && !filepath.IsAbs(path) {
		cwd, err := pathjoin.PhysicalWorkingDir()
		if err != nil {
			return "", err
		}
		path = strings.TrimSuffix(cwd, "/") + "/" + path
	} else if filepath.Separator != '/' {
		path, err = filepath.Abs(path)
		if err != nil {
			return "", err
		}
	}
	return filepath.EvalSymlinks(path)
}

func cleanRelativeDir(value string) (string, error) {
	clean := filepath.ToSlash(filepath.Clean(value))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("sidecar target must be a relative directory: %q", value)
	}
	return clean, nil
}

func copyFingerprintFile(ctx context.Context, source string, root *os.Root, target string) (int64, string, error) {
	// Parent aliases disagree with the lexical paths retained during pruning.
	parent := "."
	for _, component := range strings.Split(filepath.Dir(target), string(filepath.Separator)) {
		parent = filepath.Join(parent, component)
		info, err := root.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return 0, "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return 0, "", fmt.Errorf("sidecar target directory symlink is not allowed: %s", parent)
		}
	}
	if err := root.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, "", err
	}
	in, err := os.Open(source) // #nosec G304 -- source is selected by the caller and validated as a regular file.
	if err != nil {
		return 0, "", err
	}
	defer in.Close()
	// Keep the staged name short and distinct from the destination, including
	// when the two names are compared on a case-insensitive filesystem.
	prefix := "..sidecar-"
	if strings.HasPrefix(filepath.Base(target), "..") {
		prefix = ".sidecar-"
	}
	tmpPath := filepath.Join(filepath.Dir(target), prefix+rand.Text())
	tmp, err := createPrivateFile(root, tmpPath)
	if err != nil {
		return 0, "", err
	}
	committed := false
	defer func() {
		if !committed {
			_ = root.Remove(tmpPath)
		}
	}()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, hash), in)
	if err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if err := tmp.Close(); err != nil {
		return 0, "", err
	}
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	if err := root.Rename(tmpPath, target); err != nil {
		return 0, "", err
	}
	committed = true
	return size, hex.EncodeToString(hash.Sum(nil)), nil
}

func sidecarOnDiskRel(fsys fs.FS, rel string) (string, error) {
	rel = filepath.ToSlash(rel)
	if rel == "" || rel == "." {
		return rel, nil
	}
	parent := "."
	parts := strings.Split(rel, "/")
	resolved := make([]string, 0, len(parts))
	for _, component := range parts {
		if component == "" || component == "." {
			continue
		}
		chosen, err := sidecarListedComponent(fsys, parent, component)
		if err != nil {
			return "", err
		}
		resolved = append(resolved, chosen)
		if parent == "." {
			parent = chosen
		} else {
			parent += "/" + chosen
		}
	}
	return strings.Join(resolved, "/"), nil
}

func sidecarListedComponent(fsys fs.FS, parent, requested string) (string, error) {
	entries, err := fs.ReadDir(fsys, parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return requested, nil
		}
		return "", err
	}
	fold := ""
	folds := 0
	for _, entry := range entries {
		name := entry.Name()
		if name == requested {
			return name, nil
		}
		if strings.EqualFold(name, requested) {
			folds++
			fold = name
		}
	}
	if folds == 1 {
		return fold, nil
	}
	return requested, nil
}

// A caller can cancel while deciding whether to copy or remove an entry.
func selectSidecar(ctx context.Context, predicate func(string) bool, path string) (bool, error) {
	selected := predicate == nil || predicate(path)
	return selected, ctx.Err()
}

func pruneSidecarTree(ctx context.Context, root *os.Root, keep map[string]struct{}, shouldPrune func(relativePath string) bool) error {
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if _, ok := keep[path]; ok {
			return nil
		}
		if selected, err := selectSidecar(ctx, shouldPrune, path); err != nil || !selected {
			return err
		}
		if err := root.Remove(filepath.FromSlash(path)); err != nil {
			return fmt.Errorf("remove stale sidecar %s: %w", path, err)
		}
		return nil
	})
}

// Both paths are resolved absolute directories. Walk the deeper path first
// so siblings meet at their common ancestor without querying its parents.
func pathsOverlap(left, right string, lstat func(string) (os.FileInfo, error)) (bool, error) {
	leftRoot, err := lstat(left)
	if err != nil {
		return false, err
	}
	rightRoot, err := lstat(right)
	if err != nil {
		return false, err
	}
	type lineage struct {
		names []string
		info  os.FileInfo
	}
	a := lineage{sidecarAncestors(left), leftRoot}
	b := lineage{sidecarAncestors(right), rightRoot}
	for {
		if os.SameFile(a.info, rightRoot) || os.SameFile(b.info, leftRoot) {
			return true, nil
		}
		if os.SameFile(a.info, b.info) {
			return false, nil
		}
		// Distinct directories with the same resolved parent are siblings.
		// The caller may traverse that parent without being able to stat it.
		if len(a.names) > 1 && len(b.names) > 1 && sameSidecarParent(a.names[1], b.names[1]) {
			return false, nil
		}
		next, origin, other, originInfo := &a, left, right, leftRoot
		if len(b.names) > len(a.names) {
			next, origin, other, originInfo = &b, right, left, rightRoot
		}
		if len(next.names) == 1 {
			return false, nil
		}
		next.names = next.names[1:]
		parent := next.names[0]
		next.info, err = lstat(parent)
		if errors.Is(err, fs.ErrPermission) {
			// If parent aliases the other root, the same suffix under that
			// root must reach origin. This lookup uses accessible directories
			// even when (for example) a share denies a stat of its root.
			suffix, relErr := filepath.Rel(parent, origin)
			if relErr != nil {
				return false, relErr
			}
			matches, err := sidecarSuffixMatches(other, suffix, originInfo, lstat)
			if matches || err != nil {
				return matches, err
			}
			next.info = nil
		} else if err != nil {
			return false, err
		}
	}
}

// Only directory entries on the resolved path can establish ancestry. A
// symlink in a disjoint destination can point back into the source.
func sidecarSuffixMatches(root, suffix string, want os.FileInfo, lstat func(string) (os.FileInfo, error)) (bool, error) {
	var info os.FileInfo
	for _, component := range strings.Split(suffix, string(filepath.Separator)) {
		root = filepath.Join(root, component)
		var err error
		info, err = lstat(root)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false, nil
		}
	}
	return os.SameFile(info, want), nil
}

// Windows can preserve the input casing of a UNC server or share. Compare
// only the volume that way: directories below it can be case-sensitive.
func sameSidecarParent(a, b string) bool {
	if a == b {
		return true
	}
	av, bv := filepath.VolumeName(a), filepath.VolumeName(b)
	return av != "" && strings.EqualFold(av, bv) && a[len(av):] == b[len(bv):]
}

func sidecarAncestors(dir string) []string {
	var names []string
	for {
		names = append(names, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			return names
		}
		dir = parent
	}
}
