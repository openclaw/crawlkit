package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/openclaw/crawlkit/control"
)

func TestDefaultBinariesCoversFamily(t *testing.T) {
	want := []string{"gitcrawl", "discrawl", "notcrawl", "wacrawl", "telecrawl", "slacrawl", "graincrawl", "imsgcrawl", "photoscrawl", "weicrawl"}
	if got := DefaultBinaries(); !reflect.DeepEqual(got, want) {
		t.Fatalf("default binaries = %v, want %v", got, want)
	}
	first := DefaultBinaries()
	first[0] = "changed"
	if got := DefaultBinaries()[0]; got != want[0] {
		t.Fatalf("caller mutated defaults: %q", got)
	}
}

func TestDiscoverUsesOnlySelectedMetadataAndSupportedJobs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("synthetic POSIX executable fixtures")
	}
	dir := t.TempDir()
	for _, id := range []string{"graincrawl", "imsgcrawl", "photoscrawl", "weicrawl"} {
		manifest := control.NewManifest(id, id, id)
		command := "sync"
		if id == "photoscrawl" {
			command = "import_apple"
		}
		manifest.Commands = map[string]control.Command{
			command: {Argv: []string{id, command, "--json"}, Mutates: true},
		}
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf("#!/bin/sh\n[ \"$#\" = 2 ] && [ \"$1\" = metadata ] && [ \"$2\" = --json ] || exit 9\nprintf '%%s\\n' '%s'\n", data)
		if err := os.WriteFile(filepath.Join(dir, id), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	apps := Discover(context.Background(), nil)
	found := 0
	for _, app := range apps {
		if !app.Found {
			continue
		}
		found++
		if app.Manifest == nil || app.Legacy || app.Error != "" {
			t.Fatalf("metadata not used: %+v", app)
		}
		job, ok := DefaultJobForApp(app, nil)
		if app.ID == "photoscrawl" {
			if ok {
				t.Fatalf("discovery enabled automatic photo ingestion: %+v", job)
			}
		} else if !ok || !reflect.DeepEqual(job.Command, []string{app.Path, "sync", "--json"}) {
			t.Fatalf("manifest sync not retained: app=%+v job=%+v", app, job)
		}
	}
	if found != 4 {
		t.Fatalf("found = %d, want 4", found)
	}
	explicit := Discover(context.Background(), []string{"graincrawl", "graincrawl", " "})
	if len(explicit) != 1 || explicit[0].ID != "graincrawl" {
		t.Fatalf("explicit override/deduplication changed: %+v", explicit)
	}
	if err := os.WriteFile(filepath.Join(dir, "weicrawl"), []byte("#!/bin/sh\nprintf '{invalid}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	invalid := Discover(context.Background(), []string{"weicrawl"})[0]
	if invalid.Manifest != nil || invalid.Legacy {
		t.Fatalf("invalid metadata received invented manifest: %+v", invalid)
	}
}

func TestDiscoverReportsInvalidMetadata(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("synthetic POSIX executable fixtures")
	}
	for _, tc := range []struct {
		name, binary, body, wantError string
		legacy                        bool
	}{
		{"invalid JSON", "customcrawl", "{", "parse metadata", false},
		{"missing ID", "customcrawl", "{}", "manifest ID", false},
		{"legacy fallback", "slacrawl", "{", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, tc.binary)
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '%s'\n", tc.body)
			if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			app := Discover(context.Background(), []string{tc.binary})[0]
			if !app.Found || app.Path != exe || app.Legacy != tc.legacy {
				t.Fatalf("discovered app = %+v", app)
			}
			if tc.legacy {
				if app.Error != "" || app.Manifest == nil || app.Manifest.ID != tc.binary {
					t.Fatalf("legacy metadata fallback = %+v", app)
				}
			} else if !strings.Contains(app.Error, tc.wantError) || app.Manifest != nil {
				t.Fatalf("invalid metadata app = %+v; want error containing %q without a manifest", app, tc.wantError)
			}
		})
	}
}

func TestDiscoverLegacyBinaryPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("synthetic POSIX executable fixtures")
	}
	dir := filepath.Join(t.TempDir(), "bin space")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("PATH", dir)
	for _, binary := range []string{"wacrawl", "telecrawl", "slacrawl"} {
		exe := filepath.Join(dir, binary)
		if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 2\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, selected := range []string{binary, exe, "./" + binary} {
			t.Run(selected, func(t *testing.T) {
				app := Discover(context.Background(), []string{selected})[0]
				if !app.Found || !app.Legacy || app.ID != binary || app.Binary != selected || app.Manifest == nil || app.Error != "" {
					t.Fatalf("legacy discovery = %+v", app)
				}
				job, ok := DefaultJobForApp(app, nil)
				if !ok || len(job.Command) == 0 || job.Command[0] != app.Path {
					t.Fatalf("selected executable lost: app=%+v, job=%+v", app, job)
				}
			})
		}
	}
}

func TestLegacyManifestAcceptsWindowsExeNames(t *testing.T) {
	cases := []struct {
		binary string
		id     string
	}{
		{binary: "wacrawl.exe", id: "wacrawl"},
		{binary: "WACRAWL.EXE", id: "wacrawl"},
		{binary: filepath.Join("Apps", "telecrawl.exe"), id: "telecrawl"},
		{binary: "wacrawl", id: "wacrawl"},
		{binary: "telecrawl", id: "telecrawl"},
		{binary: "slacrawl", id: "slacrawl"},
	}
	for _, tc := range cases {
		manifest, ok := LegacyManifest(tc.binary)
		if !ok || manifest.ID != tc.id {
			t.Fatalf("LegacyManifest(%q) = (%q, %v), want id %q", tc.binary, manifest.ID, ok, tc.id)
		}
	}
	if _, ok := LegacyManifest("other"); ok {
		t.Fatal("unrelated name matched")
	}
}

func TestDiscoveredRelativeExecutableRunsFromAnotherDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("synthetic POSIX executable fixture")
	}
	binDir := t.TempDir()
	executable := filepath.Join(binDir, "wacrawl")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nif [ \"$1\" = metadata ]; then exit 2; fi\nprintf 'synthetic crawler ran\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(binDir)
	app := Discover(context.Background(), []string{"./wacrawl"})[0]
	job, ok := DefaultJobForApp(app, nil)
	if !app.Found || !app.Legacy || !ok {
		t.Fatalf("relative discovery = %+v, job = %+v", app, job)
	}
	cfg := DefaultConfig()
	cfg.Jobs = map[string]Job{"wacrawl": job}
	paths, err := Save(filepath.Join(t.TempDir(), "crawlctl.toml"), cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	loaded, _, err := Load(paths.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	records, err := Run(context.Background(), RunOptions{Config: loaded, Paths: paths, Names: []string{"wacrawl"}})
	if err != nil || len(records) != 1 || records[0].Status != "success" {
		t.Fatalf("relative selection from another directory: records = %+v, error = %v", records, err)
	}
	if app.Path != executable || loaded.Jobs["wacrawl"].Command[0] != executable {
		t.Fatalf("selected executable not retained absolutely: app = %+v, command = %v", app, loaded.Jobs["wacrawl"].Command)
	}
}
