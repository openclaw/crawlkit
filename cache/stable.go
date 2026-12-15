package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openclaw/crawlkit/internal/pathjoin"
)

// DefaultStableAttempts is the attempt count CopyStable uses when
// StableOptions.Attempts is not positive.
const DefaultStableAttempts = 5

// StableOptions tunes CopyStable and CopyStableFiles. The zero value is valid.
type StableOptions struct {
	// Attempts is how many times the copy is tried before the source is
	// reported busy. Nonpositive means DefaultStableAttempts.
	Attempts int
	// Settle is a pause between the last byte copied and the final stat of the
	// source, so a write through a memory mapping that has not yet moved the
	// modification time can show up. Zero skips the pause.
	Settle time.Duration
	// RetryWait is the pause before attempt n+1 after attempt n found the
	// source changing. Zero retries immediately.
	RetryWait time.Duration
	// MaxBytes bounds the total size of the source files. Nonpositive means
	// unbounded.
	MaxBytes int64
	// CheckFreeSpace requires the temp filesystem to have room for the
	// copy plus FreeSpaceHeadroom bytes before each attempt. Where the free
	// space cannot be measured the check is skipped.
	CheckFreeSpace    bool
	FreeSpaceHeadroom int64
	// TempDir is the parent of the private copy directory. Empty means the
	// system temp directory.
	TempDir string
	// AllowMissing skips a source file that does not exist or disappears
	// during an attempt, for stores that delete files while they run. It is
	// never applied to a single-file CopyStable.
	AllowMissing bool
	// Verify checks the finished copies, in source order, after the source
	// proved stable. A failure ends the call without further attempts.
	Verify func(ctx context.Context, copies []string) error

	// afterCopy runs after each attempt's bytes are copied and before the
	// source is stat-ed again. Tests use it to simulate a live writer.
	afterCopy func(attempt int)
	// beforeAttempt runs at the start of each attempt, and afterStat after
	// the preflight stats and before any source is opened.
	beforeAttempt func(attempt int)
	afterStat     func(attempt int)
}

// SourceBusyError reports that the source changed (size, modification time or
// file identity) during every attempt, so no consistent copy was made. Callers
// can retry later.
type SourceBusyError struct {
	Path     string
	Attempts int
	// Reason describes the last change observed: sizes and times only.
	Reason string
}

func (e *SourceBusyError) Error() string {
	return fmt.Sprintf("cache: source changed during all %d copy attempts: %s (%s)", e.Attempts, e.Path, e.Reason)
}

// InsufficientSpaceError reports that the temp filesystem cannot hold a copy.
type InsufficientSpaceError struct {
	Dir   string
	Need  uint64 // bytes required, including headroom, capped at math.MaxUint64
	Avail uint64
}

func (e *InsufficientSpaceError) Error() string {
	return fmt.Sprintf("cache: need %d bytes free in %s for a stable copy, have %d", e.Need, e.Dir, e.Avail)
}

// CopyStable takes a stable private copy of one live file and returns its
// path. It is CopyStableFiles with a single source.
func CopyStable(ctx context.Context, src string, opts StableOptions) (path string, cleanup func(), err error) {
	opts.AllowMissing = false
	_, paths, cleanup, err := CopyStableFiles(ctx, []string{src}, opts)
	if err != nil {
		return "", cleanup, err
	}
	return paths[0], cleanup, nil
}

// CopyStableFiles copies live files, in the order given, into a new private
// directory (mode 0700, files 0600; a current-user-only ACL on Windows) and returns that directory and the copies
// in source order. Copies keep their source base names, which must be unique.
// The order is the caller's: copy the files a store reads first (data) before
// the files that point at them (manifests).
//
// An attempt is accepted only when every source has the same size,
// modification time and file identity (where the platform exposes one) before
// and after the copy, and the bytes copied equal the size. Otherwise the
// attempt is discarded and retried, up to opts.Attempts, then a
// *SourceBusyError is returned. This gives a coherent copy of a file that a
// writer rewrites in place only if the writer's change is visible to stat; use
// Settle for lazily flushed writes and Verify for provider-specific checks.
//
// cleanup is never nil and is idempotent. Cleanup is also attempted on every
// error, a panic, and when ctx is cancelled, even after success. Close open copy
// handles before final cleanup; if the OS blocks deletion, cleanup can be retried.
func CopyStableFiles(ctx context.Context, srcs []string, opts StableOptions) (dir string, paths []string, cleanup func(), err error) {
	noop := func() {}
	if len(srcs) == 0 {
		return "", nil, noop, errors.New("cache: no source files")
	}
	seen := map[string]bool{}
	for _, s := range srcs {
		b := filepath.Base(s)
		if s == "" || b == "." || b == string(filepath.Separator) || seen[b] {
			return "", nil, noop, fmt.Errorf("cache: source needs a unique file name: %q", s)
		}
		seen[b] = true
	}
	attempts := opts.Attempts
	if attempts <= 0 {
		attempts = DefaultStableAttempts
	}
	tmp, setupErr := makeStableDir(opts.TempDir)
	if tmp == "" {
		return "", nil, noop, fmt.Errorf("cache: create stable copy dir: %w", setupErr)
	}
	absolute, selected := stableStagePaths(tmp)
	removeDir := os.RemoveAll
	if setupErr != nil {
		// The stage was created, but its mode or ACL could not be established.
		// It has received no files from us.
		removeDir = os.Remove
	}
	var cleanupMu sync.Mutex
	removed := false
	remove := func() {
		cleanupMu.Lock()
		defer cleanupMu.Unlock()
		if !removed {
			err := removeDir(selected)
			removed = err == nil || errors.Is(err, os.ErrNotExist)
		}
	}
	succeeded := false
	defer func() {
		if !succeeded {
			remove()
		}
	}()

	if setupErr != nil {
		return "", nil, remove, fmt.Errorf("cache: create stable copy dir: %w", setupErr)
	}

	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", nil, remove, err
		}
		copies, err := copyStableOnce(ctx, srcs, tmp, attempt, opts)
		if err != nil {
			if _, busy := err.(*SourceBusyError); !busy || attempt == attempts {
				return "", nil, remove, err
			}
			if err := sleepContext(ctx, opts.RetryWait); err != nil {
				return "", nil, remove, err
			}
			continue
		}
		reportDir, copies := stableReportPaths(tmp, copies, selected, absolute)
		if opts.Verify != nil {
			if err := opts.Verify(ctx, copies); err != nil {
				return "", nil, remove, err
			}
		}
		if err := ctx.Err(); err != nil {
			return "", nil, remove, err
		}
		succeeded = true
		stop := context.AfterFunc(ctx, remove)
		return reportDir, copies, func() { stop(); remove() }, nil
	}
}

// Bind a relative spelling to the starting directory and remember a physical
// path for cleanup before any callbacks can change cwd or retarget a symlink.
// A short literal spelling can still work when path expansion fails.
func stableStagePaths(dir string) (absolute, physical string) {
	if runtime.GOOS == "windows" {
		return dir, dir
	}
	selected, err := os.Stat(dir)
	if err != nil {
		return dir, dir
	}
	same := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && os.SameFile(selected, info)
	}
	absolute = dir
	if !filepath.IsAbs(dir) {
		if cwd, err := syscall.Getwd(); err == nil {
			candidate := strings.TrimRight(cwd, "/") + "/" + dir
			if same(candidate) {
				absolute = candidate
			}
		}
	}
	physical, err = filepath.EvalSymlinks(absolute)
	if err == nil && same(physical) {
		return absolute, physical
	}
	return absolute, absolute
}

// Return one usable prefix for every copy. The absolute spelling through a
// short alias can fit even when the fully expanded pathname does not.
func stableReportPaths(dir string, copies []string, physical, absolute string) (string, []string) {
	for _, prefix := range []string{physical, absolute} {
		if prefix == dir {
			return dir, copies
		}
		if len(copies) == 0 {
			return prefix, copies
		}
		paths := make([]string, 0, len(copies))
		for _, copyPath := range copies {
			path := pathjoin.Under(prefix, filepath.Base(copyPath))
			if _, err := os.Lstat(path); err != nil {
				break
			}
			paths = append(paths, path)
		}
		if len(paths) == len(copies) {
			return prefix, paths
		}
	}
	return dir, copies
}

type stableSource struct {
	path   string
	before fs.FileInfo
	opened fs.FileInfo
	copy   string
	n      int64
}

func checkStableBudgets(files []*stableSource, dir string, opts StableOptions) error {
	if opts.MaxBytes <= 0 && !opts.CheckFreeSpace {
		return nil
	}
	// Each stat size fits in int64, but a set of files and its headroom may
	// exceed even uint64. Keep the exact total until the space comparison.
	var total big.Int
	for _, file := range files {
		total.Add(&total, big.NewInt(file.before.Size()))
	}
	if opts.MaxBytes > 0 && total.Cmp(big.NewInt(opts.MaxBytes)) > 0 {
		return fmt.Errorf("source files are %s bytes, exceed limit %d", &total, opts.MaxBytes)
	}
	if !opts.CheckFreeSpace {
		return nil
	}
	avail, measured, err := freeBytes(dir)
	if err != nil {
		return fmt.Errorf("measure free space: %w", err)
	}
	if !measured {
		return nil
	}
	if opts.FreeSpaceHeadroom > 0 {
		total.Add(&total, big.NewInt(opts.FreeSpaceHeadroom))
	}
	if !total.IsUint64() {
		space := &InsufficientSpaceError{Dir: dir, Need: math.MaxUint64, Avail: avail}
		return fmt.Errorf("required space is %s bytes: %w", &total, space)
	}
	if need := total.Uint64(); need > avail {
		return &InsufficientSpaceError{Dir: dir, Need: need, Avail: avail}
	}
	return nil
}

// copyStableOnce returns a SourceBusyError for changes a new attempt can recover from.
func copyStableOnce(ctx context.Context, srcs []string, dir string, attempt int, opts StableOptions) (copies []string, err error) {
	busy := func(path, reason string) error {
		return &SourceBusyError{Path: path, Attempts: attempt, Reason: reason}
	}
	if opts.beforeAttempt != nil {
		opts.beforeAttempt(attempt)
	}
	if err := clearDir(dir); err != nil {
		return nil, err
	}
	var files []*stableSource
	for _, p := range srcs {
		info, err := statStableSource(p)
		if err != nil {
			if opts.AllowMissing && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("stat source: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("source is not a regular file: %s", p)
		}
		files = append(files, &stableSource{path: p, before: info})
	}
	if err := checkStableBudgets(files, dir, opts); err != nil {
		return nil, err
	}
	if opts.afterStat != nil {
		opts.afterStat(attempt)
	}

	var buffer []byte
	if len(files) > 0 {
		buffer = make([]byte, 1<<20)
	}
	for i := 0; i < len(files); i++ {
		f := files[i]
		missing, reason, err := copyStableFile(ctx, f, dir, buffer)
		if err != nil {
			return nil, err
		}
		if missing {
			if !opts.AllowMissing {
				// A live writer removed it after the preflight stat: retry.
				return nil, busy(f.path, filepath.Base(f.path)+" disappeared between stat and open")
			}
			files = append(files[:i], files[i+1:]...)
			i--
			continue
		}
		if reason != "" {
			return nil, busy(f.path, reason)
		}
	}
	if opts.afterCopy != nil {
		opts.afterCopy(attempt)
	}
	if err := sleepContext(ctx, opts.Settle); err != nil {
		return nil, err
	}
	for _, f := range files {
		after, err := statStableSource(f.path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				if opts.AllowMissing {
					if rerr := os.Remove(f.copy); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
						return nil, fmt.Errorf("remove copy of vanished source: %w", rerr)
					}
					continue
				}
				return nil, busy(f.path, fmt.Sprintf("%s disappeared during the copy", filepath.Base(f.path)))
			}
			return nil, fmt.Errorf("stat source: %w", err)
		}
		name := filepath.Base(f.path)
		switch {
		case !os.SameFile(f.before, after):
			return nil, busy(f.path, name+" was replaced")
		case f.before.Size() != after.Size() || f.opened.Size() != f.before.Size():
			return nil, busy(f.path, fmt.Sprintf("%s size %d before, %d at open, %d after", name, f.before.Size(), f.opened.Size(), after.Size()))
		case !f.before.ModTime().Equal(after.ModTime()) || !f.opened.ModTime().Equal(f.before.ModTime()):
			return nil, busy(f.path, fmt.Sprintf("%s modification time moved %s during the copy", name, after.ModTime().Sub(f.before.ModTime())))
		case f.n != f.before.Size():
			return nil, busy(f.path, fmt.Sprintf("%s copied %d of %d bytes", name, f.n, f.before.Size()))
		}
		copies = append(copies, f.copy)
	}
	return copies, nil
}

// copyStableFile copies one source. missing reports a file that vanished
// before it could be opened; reason is a non-empty retryable change.
func copyStableFile(ctx context.Context, f *stableSource, dir string, buffer []byte) (missing bool, reason string, err error) {
	in, err := os.Open(f.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, "", nil
		}
		return false, "", fmt.Errorf("open source: %w", err)
	}
	defer func() { _ = in.Close() }()
	opened, err := in.Stat()
	if err != nil {
		return false, "", fmt.Errorf("stat open source: %w", err)
	}
	if !opened.Mode().IsRegular() {
		return false, "", fmt.Errorf("source is not a regular file: %s", f.path)
	}
	if !os.SameFile(opened, f.before) {
		return false, filepath.Base(f.path) + " was swapped between stat and open", nil
	}
	f.opened = opened
	// The size and space checks approved before.Size(). A source that grew
	// since then is unstable: report it before writing anything.
	if opened.Size() != f.before.Size() {
		return false, fmt.Sprintf("%s size %d before, %d at open", filepath.Base(f.path), f.before.Size(), opened.Size()), nil
	}
	f.copy = pathjoin.Under(dir, filepath.Base(f.path))
	out, err := os.OpenFile(f.copy, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, "", fmt.Errorf("create stable copy: %w", err)
	}
	if runtime.GOOS != "windows" {
		if info, err := out.Stat(); err != nil || info.Mode().Perm() != 0o600 {
			if err := out.Chmod(0o600); err != nil {
				_ = out.Close()
				return false, "", fmt.Errorf("chmod stable copy: %w", err)
			}
		}
	}
	// Copy at most the approved size plus one byte, so a source that keeps
	// growing cannot outrun the size and space checks; the extra byte shows
	// the growth.
	f.n, err = copyStableBytes(ctx, out, in, buffer, f.before.Size())
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false, "", err
		}
		return false, "", fmt.Errorf("copy source: %w", err)
	}
	if f.n > f.before.Size() {
		return false, fmt.Sprintf("%s grew past %d bytes during the copy", filepath.Base(f.path), f.before.Size()), nil
	}
	return false, "", nil
}

func clearDir(dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read stable copy dir: %w", err)
	}
	for _, e := range ents {
		if err := os.RemoveAll(pathjoin.Under(dir, e.Name())); err != nil {
			return fmt.Errorf("clear stable copy dir: %w", err)
		}
	}
	return nil
}

func copyStableBytes(ctx context.Context, w io.Writer, src io.Reader, buf []byte, approved int64) (int64, error) {
	// At the largest representable file size, adding the growth byte
	// would wrap the limit and make the first read return EOF.
	limit := approved
	if limit < math.MaxInt64 {
		limit++
	}
	r := io.LimitReader(src, limit)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			wn, werr := w.Write(buf[:n])
			total += int64(wn)
			if werr != nil {
				return total, werr
			}
		}
		if errors.Is(rerr, io.EOF) {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
