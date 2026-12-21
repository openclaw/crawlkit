package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestHomeExpansionPreservesSymlinkTraversal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink traversal fixture")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	target := filepath.Join(dir, "target")
	for _, path := range []string{home, filepath.Join(target, "child")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	setTestHome(t, home)
	if err := os.Symlink(filepath.Join(target, "child"), filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ dir, value string }{{home, "neighbor"}, {target, "selected"}} {
		if err := os.WriteFile(filepath.Join(entry.dir, "config.toml"), []byte("value = '"+entry.value+"'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := "~/link/../config.toml"
	var cfg map[string]string
	if err := LoadTOML(path, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["value"] != "selected" {
		t.Errorf("loaded %q, want selected", cfg["value"])
	}
	if err := WriteTOML(path, map[string]string{"value": "updated"}, 0); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ dir, value string }{{home, "neighbor"}, {target, "updated"}} {
		var got map[string]string
		if err := LoadTOML(filepath.Join(entry.dir, "config.toml"), &got); err != nil {
			t.Fatal(err)
		}
		if got["value"] != entry.value {
			t.Errorf("config in %s = %q, want %q", entry.dir, got["value"], entry.value)
		}
	}
	if err := WriteTOML("~/link/../new/config.toml", map[string]string{"value": "new"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "new", "config.toml")); err != nil {
		t.Fatalf("config missing from selected new directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "new")); !os.IsNotExist(err) {
		t.Fatalf("created a neighboring directory: %v", err)
	}
}

func TestWriteTOMLHonorsReplacementPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	for _, mode := range []os.FileMode{0, 0o600, 0o640, 0o644} {
		t.Run(mode.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte("value = 'old'\n"), 0o666); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o666); err != nil {
				t.Fatal(err)
			}
			if err := WriteTOML(path, map[string]string{"value": "replacement"}, mode); err != nil {
				t.Fatal(err)
			}
			want := mode
			if want == 0 {
				want = 0o600
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != want {
				t.Fatalf("mode = %v, error = %v, want %o", info, err, want)
			}
		})
	}
}

func TestWriteTOMLPreservesFileOnMarshalFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	before := []byte("value = 'old'\n")
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteTOML(path, map[string]any{"unsupported": make(chan int)}, 0); err == nil {
		t.Fatal("expected marshal failure")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != string(before) {
		t.Fatalf("existing config changed: %q, %v", data, err)
	}
}

func TestWriteTOMLPreservesLinkSemantics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX link and permission fixtures")
	}
	for _, kind := range []string{"symlink", "hardlink", "dangling symlink"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "target.toml")
			link := filepath.Join(dir, "config.toml")
			if kind != "dangling symlink" {
				if err := os.WriteFile(target, []byte("old = true\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			create := os.Symlink
			if kind == "hardlink" {
				create = os.Link
			}
			if err := create(target, link); err != nil {
				t.Skipf("link unavailable: %v", err)
			}
			if err := WriteTOML(link, map[string]bool{"updated": true}, 0); err != nil {
				t.Fatal(err)
			}
			var got map[string]bool
			if err := LoadTOML(target, &got); err != nil || !got["updated"] {
				t.Fatalf("linked target = %v, error = %v", got, err)
			}
			info, err := os.Stat(target)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("linked target mode = %v, error = %v", info, err)
			}
		})
	}
}

func TestDefaultPathsUseConfigDir(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	paths, err := (App{Name: "thingcrawl"}).DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	wantBase := filepath.Join(home, ".config", "thingcrawl")
	if paths.BaseDir != wantBase {
		t.Fatalf("base dir = %q, want %q", paths.BaseDir, wantBase)
	}
	if paths.ConfigPath != filepath.Join(wantBase, "config.toml") {
		t.Fatalf("config path = %q", paths.ConfigPath)
	}
}

func TestPlatformDefaultPathsUseXDGDirs(t *testing.T) {
	home := t.TempDir()
	configHome := filepath.Join(home, "xdg-config")
	dataHome := filepath.Join(home, "xdg-data")
	cacheHome := filepath.Join(home, "xdg-cache")
	stateHome := filepath.Join(home, "xdg-state")
	setTestHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("XDG_STATE_HOME", stateHome)

	app := App{Name: "thingcrawl", PlatformDirs: true}
	paths, err := app.DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if paths.ConfigPath != filepath.Join(configHome, "thingcrawl", "config.toml") {
		t.Fatalf("config path = %q", paths.ConfigPath)
	}
	if paths.DBPath != filepath.Join(dataHome, "thingcrawl", "thingcrawl.db") {
		t.Fatalf("db path = %q", paths.DBPath)
	}
	if paths.CacheDir != filepath.Join(cacheHome, "thingcrawl") {
		t.Fatalf("cache dir = %q", paths.CacheDir)
	}
	if paths.LogDir != filepath.Join(stateHome, "thingcrawl", "logs") {
		t.Fatalf("log dir = %q", paths.LogDir)
	}
	if paths.ShareDir != filepath.Join(dataHome, "thingcrawl", "share") {
		t.Fatalf("share dir = %q", paths.ShareDir)
	}
}

func TestPlatformDefaultPathsUsePlatformFallbacks(t *testing.T) {
	for _, mode := range []string{"unset", "relative"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			configHome, dataHome, cacheHome, stateHome := defaultPlatformTestDirs(home)
			setTestHome(t, home)
			clearXDGEnv(t)
			if mode == "relative" {
				t.Setenv("XDG_CONFIG_HOME", "relative-config")
				t.Setenv("XDG_DATA_HOME", "relative-data")
				t.Setenv("XDG_CACHE_HOME", "relative-cache")
				t.Setenv("XDG_STATE_HOME", "relative-state")
			}

			paths, err := (App{Name: "thingcrawl", PlatformDirs: true}).DefaultPaths()
			if err != nil {
				t.Fatal(err)
			}
			want := Paths{
				BaseDir:    filepath.Join(dataHome, "thingcrawl"),
				ConfigPath: filepath.Join(configHome, "thingcrawl", "config.toml"),
				DBPath:     filepath.Join(dataHome, "thingcrawl", "thingcrawl.db"),
				CacheDir:   filepath.Join(cacheHome, "thingcrawl"),
				LogDir:     filepath.Join(stateHome, "thingcrawl", "logs"),
				ShareDir:   filepath.Join(dataHome, "thingcrawl", "share"),
			}
			if paths != want {
				t.Fatalf("paths = %+v, want %+v", paths, want)
			}
		})
	}
}

func TestPlatformDefaultPathsPreferExistingLegacyInstallPaths(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, ".thingcrawl")
	if err := os.MkdirAll(filepath.Join(legacy, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacy, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacy, "share"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "thingcrawl.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "config.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setTestHome(t, home)
	clearXDGEnv(t)

	app := App{Name: "thingcrawl", PlatformDirs: true, LegacyBaseDir: "~/.thingcrawl"}
	paths, err := app.DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if paths.ConfigPath != filepath.Join(legacy, "config.toml") {
		t.Fatalf("config path = %q", paths.ConfigPath)
	}
	if paths.DBPath != filepath.Join(legacy, "thingcrawl.db") {
		t.Fatalf("db path = %q", paths.DBPath)
	}
	if paths.CacheDir != filepath.Join(legacy, "cache") {
		t.Fatalf("cache dir = %q", paths.CacheDir)
	}
	if paths.LogDir != filepath.Join(legacy, "logs") {
		t.Fatalf("log dir = %q", paths.LogDir)
	}
	if paths.ShareDir != filepath.Join(legacy, "share") {
		t.Fatalf("share dir = %q", paths.ShareDir)
	}
}

func TestPlatformDefaultPathsMixLegacyAndNewLocations(t *testing.T) {
	home := t.TempDir()
	_, dataHome, _, stateHome := defaultPlatformTestDirs(home)
	legacy := filepath.Join(home, ".thingcrawl")
	newDBPath := filepath.Join(dataHome, "thingcrawl", "thingcrawl.db")
	if err := os.MkdirAll(filepath.Dir(newDBPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newDBPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacy, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacy, "share"), 0o755); err != nil {
		t.Fatal(err)
	}
	setTestHome(t, home)
	clearXDGEnv(t)

	app := App{Name: "thingcrawl", PlatformDirs: true, LegacyBaseDir: "~/.thingcrawl"}
	paths, err := app.DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if paths.DBPath != newDBPath {
		t.Fatalf("db path = %q", paths.DBPath)
	}
	if paths.CacheDir != filepath.Join(legacy, "cache") {
		t.Fatalf("cache dir = %q", paths.CacheDir)
	}
	if paths.LogDir != filepath.Join(stateHome, "thingcrawl", "logs") {
		t.Fatalf("log dir = %q", paths.LogDir)
	}
	if paths.ShareDir != filepath.Join(legacy, "share") {
		t.Fatalf("share dir = %q", paths.ShareDir)
	}
}

func TestPlatformResolveConfigPathPrefersNewConfigOverLegacy(t *testing.T) {
	home := t.TempDir()
	configHome, _, _, _ := defaultPlatformTestDirs(home)
	legacyConfig := filepath.Join(home, ".thingcrawl", "config.toml")
	newConfig := filepath.Join(configHome, "thingcrawl", "config.toml")
	if err := os.MkdirAll(filepath.Dir(legacyConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(newConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyConfig, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newConfig, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setTestHome(t, home)
	clearXDGEnv(t)

	path, err := (App{Name: "thingcrawl", PlatformDirs: true, LegacyBaseDir: "~/.thingcrawl"}).ResolveConfigPath("")
	if err != nil {
		t.Fatal(err)
	}
	if path != newConfig {
		t.Fatalf("config path = %q", path)
	}
}

func TestResolveConfigPathPrecedence(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("THINGCRAWL_CONFIG", "~/custom/config.toml")

	app := App{Name: "thingcrawl"}
	path, err := app.ResolveConfigPath("")
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(home, "custom", "config.toml") {
		t.Fatalf("env path = %q", path)
	}

	path, err = app.ResolveConfigPath("~/flag/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(home, "flag", "config.toml") {
		t.Fatalf("flag path = %q", path)
	}
}

func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
}

func clearXDGEnv(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
}

func defaultPlatformTestDirs(home string) (configHome, dataHome, cacheHome, stateHome string) {
	switch runtime.GOOS {
	case "darwin":
		appSupport := filepath.Join(home, "Library", "Application Support")
		return appSupport, appSupport, filepath.Join(home, "Library", "Caches"), appSupport
	case "windows":
		localAppData := filepath.Join(home, "AppData", "Local")
		return localAppData, localAppData, filepath.Join(localAppData, "cache"), localAppData
	default:
		return filepath.Join(home, ".config"),
			filepath.Join(home, ".local", "share"),
			filepath.Join(home, ".cache"),
			filepath.Join(home, ".local", "state")
	}
}

func TestRuntimeConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	cfg := RuntimeConfig{
		Version:  1,
		DBPath:   filepath.Join(dir, "x.db"),
		CacheDir: filepath.Join(dir, "cache"),
		LogDir:   filepath.Join(dir, "logs"),
		ShareDir: filepath.Join(dir, "share"),
	}
	if err := WriteTOML(path, cfg, 0); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		got := info.Mode().Perm()
		t.Fatalf("mode = %o", got)
	}
	var loaded RuntimeConfig
	if err := LoadTOML(path, &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded != cfg {
		t.Fatalf("loaded config = %+v, want %+v", loaded, cfg)
	}
}

func TestRuntimeDefaultsFillAndCreateDirs(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	base := filepath.Join(home, "runtime")
	defaults, err := (App{Name: "thingcrawl", BaseDir: base}).DefaultRuntimeConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg := RuntimeConfig{
		DBPath: filepath.Join(base, "custom.db"),
	}
	ApplyRuntimeDefaults(&cfg, defaults)
	if cfg.Version != 1 {
		t.Fatalf("version = %d", cfg.Version)
	}
	if cfg.DBPath != filepath.Join(base, "custom.db") {
		t.Fatalf("db path = %q", cfg.DBPath)
	}
	if cfg.CacheDir != filepath.Join(base, "cache") || cfg.LogDir != filepath.Join(base, "logs") || cfg.ShareDir != filepath.Join(base, "share") {
		t.Fatalf("runtime dirs = %#v", cfg)
	}
	if err := EnsureRuntimeDirs(cfg); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Dir(cfg.DBPath), cfg.CacheDir, cfg.LogDir, cfg.ShareDir} {
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Fatalf("runtime dir %s: info=%v err=%v", path, info, err)
		}
	}
}

func TestTokenDiagnosticDoesNotExposeValue(t *testing.T) {
	t.Setenv("SECRET_TOKEN", "super-secret")
	got := TokenDiagnosticForEnv("SECRET_TOKEN")
	want := TokenDiagnostic{Env: "SECRET_TOKEN", Present: true, Source: "env"}
	if got != want {
		t.Fatalf("diagnostic = %+v, want %+v", got, want)
	}
}

func TestApplyRuntimeDefaultsTreatsBlankPathsAsMissing(t *testing.T) {
	defaults := RuntimeConfig{Version: 1, DBPath: "archive.db", CacheDir: "cache", LogDir: "logs", ShareDir: "share"}
	cfg := RuntimeConfig{DBPath: " ", CacheDir: "\t", LogDir: "\n", ShareDir: "\u00a0"}
	for i := 0; i < 2; i++ {
		ApplyRuntimeDefaults(&cfg, defaults)
		if cfg != defaults {
			t.Fatalf("application %d returned %#v, want %#v", i+1, cfg, defaults)
		}
	}
}

func TestLegacyFallbackPreservesInaccessiblePreferredPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink loop fixture")
	}
	dir := t.TempDir()
	setTestHome(t, dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	app := App{Name: "example", PlatformDirs: true, LegacyBaseDir: filepath.Join(dir, "legacy")}
	preferred, err := app.DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	legacy, _, err := app.LegacyPaths()
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{preferred.ConfigPath, legacy.ConfigPath}, {preferred.DBPath, legacy.DBPath}} {
		if err := os.MkdirAll(filepath.Dir(pair[0]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Base(pair[0]), pair[0]); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(pair[1]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair[1], []byte("legacy"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := app.DefaultPaths()
	if err != nil || got.ConfigPath != preferred.ConfigPath || got.DBPath != preferred.DBPath {
		t.Fatalf("selected config %q and DB %q, error %v", got.ConfigPath, got.DBPath, err)
	}
	path, err := app.ResolveConfigPath("")
	if err != nil || path != preferred.ConfigPath {
		t.Fatalf("resolved %q, %v", path, err)
	}
	t.Run("symlink loop in preferred parent", func(t *testing.T) {
		child := filepath.Join(preferred.ConfigPath, "child")
		if _, err := os.Lstat(child); err == nil || os.IsNotExist(err) {
			t.Fatalf("lstat %q = %v, want a lookup error from the symlink loop", child, err)
		}
		if got := preferExistingPath(child, legacy.ConfigPath); got != child {
			t.Fatalf("preferred path = %q, want %q", got, child)
		}
	})
}

func TestAbsoluteConfigOverridesDoNotRequireHome(t *testing.T) {
	t.Setenv("HOME", "")
	app := App{Name: "app-name"}
	envPath := filepath.Join(t.TempDir(), "env.toml")
	flagPath := filepath.Join(t.TempDir(), "flag.toml")
	t.Setenv("APP_NAME_CONFIG", envPath)
	for _, tc := range []struct{ flag, want string }{{"", envPath}, {flagPath, flagPath}} {
		if got, err := app.ResolveConfigPath(tc.flag); err != nil || got != tc.want {
			t.Fatalf("resolved %q, %v; want %q", got, err, tc.want)
		}
	}
	t.Setenv("APP_NAME_CONFIG", "~/env.toml")
	home, homeErr := os.UserHomeDir()
	for _, tc := range []struct{ flag, want string }{
		{"", filepath.Join(home, "env.toml")}, {"~", home}, {"~/flag.toml", filepath.Join(home, "flag.toml")},
	} {
		path, err := app.ResolveConfigPath(tc.flag)
		if homeErr != nil {
			if err == nil || path != "" {
				t.Fatalf("unresolved home override returned %q, %v", path, err)
			}
		} else if err != nil || path != tc.want {
			t.Fatalf("resolved %q, %v; want %q", path, err, tc.want)
		}
	}
	if _, err := (App{}).ResolveConfigPath(flagPath); err == nil {
		t.Fatal("empty app name accepted")
	}
}

func TestExpandHomeWithTrailingSeparator(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home+string(filepath.Separator))
	if got, want := ExpandHome("~/config.toml"), filepath.Join(home, "config.toml"); got != want {
		t.Fatalf("expanded %q, want %q", got, want)
	}
}

func TestRuntimeDatabaseParentFollowsSelectedSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink traversal fixture")
	}
	root := t.TempDir()
	selected := filepath.Join(root, "selected")
	if err := os.MkdirAll(filepath.Join(selected, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(selected, "child"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	setTestHome(t, root)
	if err := EnsureRuntimeDirs(RuntimeConfig{DBPath: "~/link/../new/archive.db"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(selected, "new")); err != nil || !info.IsDir() {
		t.Errorf("selected directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Errorf("created neighboring directory: %v", err)
	}
}

func TestDerivedPathsKeepBaseDirectoryIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink and parent traversal")
	}
	for _, mode := range []string{"explicit", "legacy", "xdg", "home", "platform-home"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "selected")
			child := filepath.Join(target, "child")
			if err := os.MkdirAll(child, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(child, filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}
			clearXDGEnv(t)
			t.Setenv("FIXTURE_CONFIG", "")
			setTestHome(t, root)
			configure := func(base string) App {
				app := App{Name: "fixture"}
				switch mode {
				case "explicit":
					app.BaseDir = base
				case "legacy":
					app.PlatformDirs, app.LegacyBaseDir = true, base
				case "xdg":
					app.PlatformDirs = true
					for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
						t.Setenv(name, base)
					}
				default:
					app.PlatformDirs = mode == "platform-home"
					setTestHome(t, base)
				}
				return app
			}
			physical := configure(target)
			want, err := physical.DefaultPaths()
			if mode == "legacy" {
				want, _, err = physical.LegacyPaths()
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{want.CacheDir, want.LogDir, want.ShareDir, filepath.Dir(want.ConfigPath), filepath.Dir(want.DBPath)} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range []string{want.ConfigPath, want.DBPath} {
				if err := os.WriteFile(path, []byte("selected"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			app := configure(root + "/link/..")
			got, err := app.DefaultPaths()
			if err != nil {
				t.Fatal(err)
			}
			resolved, err := app.ResolveConfigPath("")
			if err != nil {
				t.Fatal(err)
			}
			for _, pair := range [][2]string{{resolved, want.ConfigPath}, {got.ConfigPath, want.ConfigPath}, {got.DBPath, want.DBPath}, {got.CacheDir, want.CacheDir}, {got.LogDir, want.LogDir}, {got.ShareDir, want.ShareDir}} {
				actual, err := os.Stat(pair[0])
				expected, wantErr := os.Stat(pair[1])
				if err != nil || wantErr != nil || !os.SameFile(actual, expected) {
					t.Fatalf("derived path %q selected a different entry from %q (%v, %v)", pair[0], pair[1], err, wantErr)
				}
			}
		})
	}
}

func TestWriteTOMLDoesNotCreateDirectoryOnMarshalFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "unused")
	err := WriteTOML(filepath.Join(dir, "config.toml"), map[string]any{"unsupported": make(chan int)}, 0)
	if err == nil {
		t.Fatal("expected marshal failure")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("parent directory after marshal failure: %v", err)
	}
}
