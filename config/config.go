package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type App struct {
	Name          string
	ConfigEnv     string
	BaseDir       string
	LegacyBaseDir string
	PlatformDirs  bool
}

type Paths struct {
	BaseDir    string `toml:"base_dir" json:"base_dir"`
	ConfigPath string `toml:"config_path" json:"config_path"`
	DBPath     string `toml:"db_path" json:"db_path"`
	CacheDir   string `toml:"cache_dir" json:"cache_dir"`
	LogDir     string `toml:"log_dir" json:"log_dir"`
	ShareDir   string `toml:"share_dir" json:"share_dir"`
}

type RuntimeConfig struct {
	Version  int    `toml:"version" json:"version"`
	DBPath   string `toml:"db_path" json:"db_path"`
	CacheDir string `toml:"cache_dir" json:"cache_dir"`
	LogDir   string `toml:"log_dir" json:"log_dir"`
	ShareDir string `toml:"share_dir" json:"share_dir"`
}

type TokenDiagnostic struct {
	Env     string `json:"env"`
	Present bool   `json:"present"`
	Source  string `json:"source,omitempty"`
}

func (a App) Normalize() (App, error) {
	app, err := a.normalizeName()
	if err != nil {
		return App{}, err
	}
	return app.withDefaultBaseDir()
}

func (a App) normalizeName() (App, error) {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		return App{}, errors.New("app name is required")
	}
	if a.ConfigEnv == "" {
		a.ConfigEnv = strings.ToUpper(strings.ReplaceAll(a.Name, "-", "_")) + "_CONFIG"
	}
	return a, nil
}

func (a App) withDefaultBaseDir() (App, error) {
	if a.BaseDir == "" && !a.PlatformDirs {
		home, err := os.UserHomeDir()
		if err != nil {
			return App{}, err
		}
		a.BaseDir = joinUnder(home, ".config", a.Name)
	}
	return a, nil
}

func (a App) DefaultPaths() (Paths, error) {
	app, err := a.Normalize()
	if err != nil {
		return Paths{}, err
	}
	paths, err := app.defaultPaths()
	if err != nil {
		return Paths{}, err
	}
	if app.PlatformDirs && strings.TrimSpace(app.BaseDir) == "" {
		paths = app.withExistingLegacyPaths(paths)
	}
	return paths, nil
}

func (app App) defaultPaths() (Paths, error) {
	if app.PlatformDirs && strings.TrimSpace(app.BaseDir) == "" {
		return platformPaths(app.Name)
	}
	return pathsUnder(app.BaseDir, app.Name), nil
}

func (a App) LegacyPaths() (Paths, bool, error) {
	app, err := a.Normalize()
	if err != nil {
		return Paths{}, false, err
	}
	if strings.TrimSpace(app.LegacyBaseDir) == "" {
		return Paths{}, false, nil
	}
	return pathsUnder(app.LegacyBaseDir, app.Name), true, nil
}

// Retain POSIX parent components in an already selected directory. The
// filesystem resolves a symlink in the base before the following "..".
func joinUnder(base string, children ...string) string {
	if runtime.GOOS != "windows" && strings.Contains("/"+base+"/", "/../") {
		return strings.TrimRight(base, "/") + "/" + filepath.Join(children...)
	}
	return filepath.Join(append([]string{base}, children...)...)
}

func pathsUnder(base, name string) Paths {
	base = ExpandHome(base)
	return Paths{
		BaseDir:    base,
		ConfigPath: joinUnder(base, "config.toml"),
		DBPath:     joinUnder(base, name+".db"),
		CacheDir:   joinUnder(base, "cache"),
		LogDir:     joinUnder(base, "logs"),
		ShareDir:   joinUnder(base, "share"),
	}
}

func (a App) ResolveConfigPath(flagPath string) (string, error) {
	app, err := a.normalizeName()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(flagPath) != "" {
		return expandHome(flagPath)
	}
	if envPath := strings.TrimSpace(os.Getenv(app.ConfigEnv)); envPath != "" {
		return expandHome(envPath)
	}
	app, err = app.withDefaultBaseDir()
	if err != nil {
		return "", err
	}
	paths, err := app.defaultPaths()
	if err != nil {
		return "", err
	}
	if app.PlatformDirs && strings.TrimSpace(app.BaseDir) == "" {
		if legacy, ok, err := app.LegacyPaths(); err != nil {
			return "", err
		} else if ok {
			return preferExistingPath(paths.ConfigPath, legacy.ConfigPath), nil
		}
	}
	return paths.ConfigPath, nil
}

func (a App) DefaultRuntimeConfig() (RuntimeConfig, error) {
	paths, err := a.DefaultPaths()
	if err != nil {
		return RuntimeConfig{}, err
	}
	return RuntimeConfig{
		Version:  1,
		DBPath:   paths.DBPath,
		CacheDir: paths.CacheDir,
		LogDir:   paths.LogDir,
		ShareDir: paths.ShareDir,
	}, nil
}

func ApplyRuntimeDefaults(cfg *RuntimeConfig, defaults RuntimeConfig) {
	if cfg.Version == 0 {
		cfg.Version = defaults.Version
	}
	if strings.TrimSpace(cfg.DBPath) == "" {
		cfg.DBPath = defaults.DBPath
	}
	if strings.TrimSpace(cfg.CacheDir) == "" {
		cfg.CacheDir = defaults.CacheDir
	}
	if strings.TrimSpace(cfg.LogDir) == "" {
		cfg.LogDir = defaults.LogDir
	}
	if strings.TrimSpace(cfg.ShareDir) == "" {
		cfg.ShareDir = defaults.ShareDir
	}
	cfg.DBPath = ExpandHome(cfg.DBPath)
	cfg.CacheDir = ExpandHome(cfg.CacheDir)
	cfg.LogDir = ExpandHome(cfg.LogDir)
	cfg.ShareDir = ExpandHome(cfg.ShareDir)
}

func EnsureRuntimeDirs(cfg RuntimeConfig) error {
	dbDir, _ := filepath.Split(cfg.DBPath)
	for _, path := range []string{dbDir, cfg.CacheDir, cfg.LogDir, cfg.ShareDir} {
		if strings.TrimSpace(path) == "" || path == "." {
			continue
		}
		if err := os.MkdirAll(ExpandHome(path), 0o755); err != nil {
			return fmt.Errorf("create runtime dir %s: %w", path, err)
		}
	}
	return nil
}

func platformPaths(name string) (Paths, error) {
	configHome, dataHome, cacheHome, stateHome, err := platformHomes()
	if err != nil {
		return Paths{}, err
	}
	dataDir := joinUnder(dataHome, name)
	configDir := joinUnder(configHome, name)
	cacheDir := joinUnder(cacheHome, name)
	stateDir := joinUnder(stateHome, name)
	return Paths{
		BaseDir:    dataDir,
		ConfigPath: joinUnder(configDir, "config.toml"),
		DBPath:     joinUnder(dataDir, name+".db"),
		CacheDir:   cacheDir,
		LogDir:     joinUnder(stateDir, "logs"),
		ShareDir:   joinUnder(dataDir, "share"),
	}, nil
}

func platformHomes() (configHome, dataHome, cacheHome, stateHome string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", "", "", fmt.Errorf("resolve user home for platform dirs: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", "", "", "", fmt.Errorf("resolve user home for platform dirs: %q is not absolute", home)
	}
	switch runtime.GOOS {
	case "darwin":
		appSupport := joinUnder(home, "Library", "Application Support")
		configHome = absoluteEnv("XDG_CONFIG_HOME", appSupport)
		dataHome = absoluteEnv("XDG_DATA_HOME", appSupport)
		cacheHome = absoluteEnv("XDG_CACHE_HOME", joinUnder(home, "Library", "Caches"))
		stateHome = absoluteEnv("XDG_STATE_HOME", appSupport)
	case "windows":
		localAppData := absoluteEnv("LOCALAPPDATA", joinUnder(home, "AppData", "Local"))
		configHome = absoluteEnv("XDG_CONFIG_HOME", localAppData)
		dataHome = absoluteEnv("XDG_DATA_HOME", localAppData)
		cacheHome = absoluteEnv("XDG_CACHE_HOME", joinUnder(localAppData, "cache"))
		stateHome = absoluteEnv("XDG_STATE_HOME", localAppData)
	default:
		configHome = absoluteEnv("XDG_CONFIG_HOME", joinUnder(home, ".config"))
		dataHome = absoluteEnv("XDG_DATA_HOME", joinUnder(home, ".local", "share"))
		cacheHome = absoluteEnv("XDG_CACHE_HOME", joinUnder(home, ".cache"))
		stateHome = absoluteEnv("XDG_STATE_HOME", joinUnder(home, ".local", "state"))
	}
	return configHome, dataHome, cacheHome, stateHome, nil
}

func absoluteEnv(name, fallback string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" || !filepath.IsAbs(value) {
		return fallback
	}
	return value
}

func (a App) withExistingLegacyPaths(paths Paths) Paths {
	legacy, ok, err := a.LegacyPaths()
	if err != nil || !ok {
		return paths
	}
	paths.ConfigPath = preferExistingPath(paths.ConfigPath, legacy.ConfigPath)
	paths.DBPath = preferExistingPath(paths.DBPath, legacy.DBPath)
	paths.CacheDir = preferExistingPath(paths.CacheDir, legacy.CacheDir)
	paths.LogDir = preferExistingPath(paths.LogDir, legacy.LogDir)
	paths.ShareDir = preferExistingPath(paths.ShareDir, legacy.ShareDir)
	return paths
}

func preferExistingPath(preferred, legacy string) string {
	// Keep an existing symlink or an inaccessible preferred location. Only
	// a missing entry allows fallback to a usable legacy target.
	if _, err := os.Lstat(preferred); os.IsNotExist(err) {
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return preferred
}

func LoadTOML(path string, dst any) error {
	data, err := os.ReadFile(ExpandHome(path))
	if err != nil {
		return err
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if err := toml.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("parse toml %s: %w", path, err)
	}
	return nil
}

func WriteTOML(path string, src any, perm os.FileMode) error {
	data, err := toml.Marshal(src)
	if err != nil {
		return fmt.Errorf("marshal toml: %w", err)
	}
	resolved := ExpandHome(path)
	dir, _ := filepath.Split(resolved)
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	if perm == 0 {
		perm = 0o600
	}
	// Apply permissions before truncation so replacement secrets are never
	// written using a pre-existing file's more permissive mode.
	file, err := os.OpenFile(resolved, os.O_WRONLY|os.O_CREATE|configWriteFlags, perm)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("config path is not a regular file: %s", resolved)
	}
	if err := file.Chmod(perm); err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	return file.Close()
}

func TokenDiagnosticForEnv(env string) TokenDiagnostic {
	env = strings.TrimSpace(env)
	if env == "" {
		return TokenDiagnostic{}
	}
	_, present := os.LookupEnv(env)
	source := ""
	if present {
		source = "env"
	}
	return TokenDiagnostic{Env: env, Present: present, Source: source}
}

func ExpandHome(path string) string {
	expanded, err := expandHome(path)
	if err != nil {
		return strings.TrimSpace(path)
	}
	return expanded
}

func expandHome(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if path == "~" {
		return home, nil
	}
	// Let the filesystem resolve symlinks before any subsequent "..".
	if !os.IsPathSeparator(home[len(home)-1]) {
		home += string(filepath.Separator)
	}
	return home + filepath.FromSlash(path[2:]), nil
}
