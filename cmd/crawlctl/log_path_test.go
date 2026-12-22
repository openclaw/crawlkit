package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openclaw/crawlkit/scheduler"
)

func TestLogsAfterChangingDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	name := filepath.Join("jobs", "config.toml")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := scheduler.DefaultConfig()
	cfg.Jobs["sync"] = scheduler.Job{Enabled: true, Command: []string{exe, "-test.run=^$"}}
	paths, err := scheduler.Save(name, cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a := app{config: name, stdout: &out, stderr: io.Discard}
	if err := a.runJobs(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	history, err := scheduler.ReadHistory(paths.History)
	if err != nil || len(history) != 1 {
		t.Fatalf("history %v, error %v", history, err)
	}
	log := history[0].LogPath
	if !filepath.IsAbs(log) {
		t.Errorf("relative log path %q", log)
	}
	if err := os.WriteFile(log, []byte("job output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir("jobs")
	a.config = "config.toml"
	for _, legacy := range []bool{false, true} {
		if legacy {
			history[0].LogPath = filepath.Join(paths.LogDir, filepath.Base(log))
			data, err := json.Marshal(history[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join("state", "runs.jsonl"), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out.Reset()
		if err := a.runLogs(nil); err != nil || out.String() != "job output\n" {
			t.Errorf("legacy=%t output=%q err=%v", legacy, out.String(), err)
		}
	}
}

func TestRunKeepsStateBySelectedConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink traversal")
	}
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("target/nested", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target/nested", "link"); err != nil {
		t.Fatal(err)
	}
	name := "link/../config.toml"
	cfg := scheduler.DefaultConfig()
	cfg.Jobs["sync"] = scheduler.Job{Enabled: true, Command: []string{"/bin/echo", "selected"}}
	if _, err := scheduler.Save(name, cfg, false); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a := app{config: name, stdout: &out, stderr: io.Discard}
	if err := a.runJobs(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"state", "logs"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("unexpected %s next to the symlink: %v", path, err)
		}
	}
	if _, err := os.Stat("target/state/crawlctl.lock"); err != nil {
		t.Error(err)
	}
	out.Reset()
	a.config = "target/config.toml"
	if err := a.runLogs(nil); err != nil || strings.TrimSpace(out.String()) != "selected" {
		t.Fatalf("logs=%q error=%v", out.String(), err)
	}
}
