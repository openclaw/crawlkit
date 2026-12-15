package scheduler

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/openclaw/crawlkit/internal/filelock"
)

// Descendants must not hold output pipes forever after a command exits or is canceled.
const commandWaitDelay = 2 * time.Second

type RunOptions struct {
	Config Config
	Paths  Paths
	Names  []string
	Stdout io.Writer
	Stderr io.Writer
	Now    func() time.Time
}

func Run(ctx context.Context, opts RunOptions) ([]RunRecord, error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if err := ensureRuntimeDirs(opts.Paths); err != nil {
		return nil, err
	}
	release, err := acquireLock(opts.Paths.LockPath)
	if err != nil {
		return nil, err
	}
	defer release()
	history, err := ReadHistory(opts.Paths.History)
	if err != nil {
		return nil, err
	}
	type jobKey struct {
		name string
		repo string
	}
	last := make(map[jobKey]RunRecord, len(history))
	for _, record := range history {
		last[jobKey{record.Job, record.Repo}] = record
	}

	names := selectedNames(opts.Config, opts.Names)
	records := []RunRecord{}
	var historyErr error
	for _, name := range names {
		job := opts.Config.Jobs[name]
		if !job.Enabled && len(opts.Names) == 0 {
			continue
		}
		expanded, err := expandJob(name, job)
		var every time.Duration
		if err == nil && len(opts.Names) == 0 {
			value := cmp.Or(strings.TrimSpace(job.Every), strings.TrimSpace(opts.Config.Runner.Every), defaultRunnerEvery)
			every, err = ParseEvery(value)
			if err != nil {
				err = fmt.Errorf("%s has invalid interval %q: %w", name, value, err)
			}
		}
		if err != nil {
			record := failedRecord(now, name, nil, "", opts.Paths.LogDir, err)
			records = append(records, record)
			if err := appendHistory(opts.Paths.History, record); err != nil && historyErr == nil {
				historyErr = err
			}
			continue
		}
		for _, item := range expanded {
			lastRun, ok := last[jobKey{name, item.repo}]
			if len(opts.Names) == 0 && !jobDue(now(), every, lastRun, ok) {
				continue
			}
			record := runCommand(ctx, now, opts.Paths.LogDir, name, item.repo, item.command, job.WorkDir, job.Env, opts.Config.Runner.MaxLogBytes)
			records = append(records, record)
			if err := appendHistory(opts.Paths.History, record); err != nil && historyErr == nil {
				historyErr = err
			}
			if record.Status == "success" {
				fmt.Fprintf(opts.Stdout, "%s ok duration=%dms\n", record.Job, record.DurationMs)
			} else {
				fmt.Fprintf(opts.Stderr, "%s failed exit=%d log=%s\n", record.Job, record.ExitCode, record.LogPath)
			}
		}
	}
	return records, historyErr
}

func jobDue(now time.Time, every time.Duration, last RunRecord, ok bool) bool {
	if !ok || last.Status != "success" {
		return true
	}
	finished, err := time.Parse(time.RFC3339, last.FinishedAt)
	if err != nil {
		return true
	}
	return now.Sub(finished) >= every
}

type expandedJob struct {
	repo    string
	command []string
}

func selectedNames(cfg Config, requested []string) []string {
	if len(requested) > 0 {
		return append([]string(nil), requested...)
	}
	names := make([]string, 0, len(cfg.Jobs))
	for name := range cfg.Jobs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func expandJob(name string, job Job) ([]expandedJob, error) {
	if len(job.Command) == 0 {
		return nil, fmt.Errorf("%s has no command", name)
	}
	hasRepo := false
	for _, arg := range job.Command {
		if strings.Contains(arg, "{repo}") {
			hasRepo = true
			break
		}
	}
	if !hasRepo {
		return []expandedJob{{command: append([]string(nil), job.Command...)}}, nil
	}
	out := make([]expandedJob, 0, len(job.Repos))
	seen := make(map[string]bool, len(job.Repos))
	for _, repo := range job.Repos {
		repo = strings.TrimSpace(repo)
		if repo == "" || seen[repo] {
			continue
		}
		seen[repo] = true
		command := make([]string, len(job.Command))
		for i, arg := range job.Command {
			command[i] = strings.ReplaceAll(arg, "{repo}", repo)
		}
		out = append(out, expandedJob{repo: repo, command: command})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s uses {repo} but has no repos", name)
	}
	return out, nil
}

func runCommand(ctx context.Context, now func() time.Time, logDir, jobName, repo string, command []string, workDir string, env []string, maxLogBytes int64) RunRecord {
	start := now()
	record := RunRecord{
		ID:        randomID(),
		Job:       jobName,
		Command:   append([]string(nil), command...),
		Repo:      repo,
		StartedAt: start.UTC().Format(time.RFC3339Nano),
		Status:    "failed",
		ExitCode:  1,
	}
	if len(command) == 0 {
		record.Error = "empty command"
		return finishRecord(now, record, start)
	}
	logPath := filepath.Join(logDir, safeName(jobName)+"-"+start.UTC().Format("20060102T150405Z")+"-"+record.ID+".log")
	record.LogPath = logPath
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		record.Error = err.Error()
		return finishRecord(now, record, start)
	}
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		record.Error = err.Error()
		return finishRecord(now, record, start)
	}
	defer logFile.Close()
	logWriter := io.Writer(logFile)
	if maxLogBytes > 0 {
		logWriter = &limitedLogWriter{w: logFile, max: maxLogBytes}
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.WaitDelay = commandWaitDelay
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = logWriter
	cmd.Stderr = logWriter
	if err := cmd.Run(); err != nil {
		record.Error = err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			record.ExitCode = exitErr.ExitCode()
		}
		return finishRecord(now, record, start)
	}
	record.Status = "success"
	record.ExitCode = 0
	return finishRecord(now, record, start)
}

type limitedLogWriter struct {
	w       io.Writer
	max     int64
	written int64
}

func (w *limitedLogWriter) Write(p []byte) (int, error) {
	if w.max <= 0 || w.written >= w.max {
		return len(p), nil
	}
	remaining := w.max - w.written
	toWrite := p
	if int64(len(toWrite)) > remaining {
		toWrite = toWrite[:remaining]
	}
	n, err := w.w.Write(toWrite)
	w.written += int64(n)
	if err != nil {
		return n, err
	}
	return len(p), nil
}

func finishRecord(now func() time.Time, record RunRecord, start time.Time) RunRecord {
	finished := now()
	record.FinishedAt = finished.UTC().Format(time.RFC3339Nano)
	record.DurationMs = max(int64(0), finished.Sub(start).Milliseconds())
	return record
}

func failedRecord(now func() time.Time, name string, command []string, repo, logDir string, err error) RunRecord {
	start := now().UTC()
	record := RunRecord{
		ID:         randomID(),
		Job:        name,
		Command:    append([]string(nil), command...),
		Repo:       repo,
		StartedAt:  start.Format(time.RFC3339Nano),
		FinishedAt: start.Format(time.RFC3339Nano),
		Status:     "failed",
		ExitCode:   1,
		Error:      err.Error(),
		LogPath:    filepath.Join(logDir, safeName(name)+"-"+start.Format("20060102T150405Z")+".log"),
	}
	return record
}

func ensureRuntimeDirs(paths Paths) error {
	for _, path := range []string{paths.LogDir, paths.StateDir} {
		if strings.TrimSpace(path) == "" {
			continue
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func acquireLock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := filelock.Acquire(path)
	if err != nil {
		if errors.Is(err, filelock.ErrLocked) {
			return nil, fmt.Errorf("crawlctl already running: %s", path)
		}
		return nil, err
	}
	fail := func(err error) (func(), error) {
		_ = lock.Close()
		return nil, err
	}
	const protocol = "crawlkit-os-lock=1\n"
	if !lock.Created {
		header := make([]byte, len(protocol))
		if _, err := lock.File.ReadAt(header, 0); err != nil || string(header) != protocol {
			return fail(fmt.Errorf("legacy or ambiguous crawlctl lock %s: stop all old runners and archive the old lock before upgrading", path))
		}
	}
	// PID and timestamp are diagnostics only. The held OS lock owns exclusion.
	data := []byte(fmt.Sprintf("%spid=%d\nstarted_at=%s\n", protocol, os.Getpid(), time.Now().UTC().Format(time.RFC3339)))
	if _, err := lock.File.WriteAt(data, 0); err != nil {
		return fail(err)
	}
	if err := lock.File.Truncate(int64(len(data))); err != nil {
		return fail(err)
	}
	return func() { _ = lock.Close() }, nil
}

func safeName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "job"
	}
	var b strings.Builder
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func randomID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
