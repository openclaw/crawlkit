package releasecheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNormalizeOptionsDefaultsBoundedHTTPClient(t *testing.T) {
	opts := normalizeOptions(Options{})
	if opts.Client == nil {
		t.Fatal("default Client is nil")
	}
	if opts.Client == http.DefaultClient {
		t.Fatal("default Client is http.DefaultClient, which has no timeout")
	}
	if opts.Client.Timeout <= 0 {
		t.Fatalf("default Client.Timeout = %s, want > 0 so a hung api.github.com cannot stall check-update", opts.Client.Timeout)
	}
	if opts.Client.Timeout != 30*time.Second {
		t.Fatalf("default Client.Timeout = %s, want 30s to match remote.NewClient", opts.Client.Timeout)
	}

	custom := &http.Client{Timeout: time.Second}
	got := normalizeOptions(Options{Client: custom})
	if got.Client != custom {
		t.Fatal("supplied Client was replaced")
	}
}

func TestCheckReportsNewReleaseAndCaches(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/repos/openclaw/gitcrawl/releases/latest" {
			t.Errorf("path = %s", r.URL.Path)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"tag_name": "v0.4.0",
			"html_url": "https://github.com/openclaw/gitcrawl/releases/tag/v0.4.0",
		})
	}))
	defer server.Close()
	oldAPI := GitHubAPI
	GitHubAPI = server.URL
	defer func() { GitHubAPI = oldAPI }()

	now := time.Date(2026, 5, 17, 10, 0, 0, 0, time.UTC)
	opts := Options{
		AppName:        "gitcrawl",
		Owner:          "openclaw",
		Repo:           "gitcrawl",
		CurrentVersion: "v0.3.2",
		CacheDir:       t.TempDir(),
		Now:            func() time.Time { return now },
		Client:         server.Client(),
	}
	result, err := Check(context.Background(), opts)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !result.UpdateAvailable || result.LatestVersion != "v0.4.0" || result.FromCache {
		t.Fatalf("result = %+v", result)
	}
	if requests != 1 {
		t.Fatalf("requests = %d", requests)
	}

	result, err = Check(context.Background(), opts)
	if err != nil {
		t.Fatalf("Check cached: %v", err)
	}
	if !result.FromCache || !result.UpdateAvailable {
		t.Fatalf("cached result = %+v", result)
	}
	if requests != 1 {
		t.Fatalf("requests after cache = %d", requests)
	}
}

func TestCheckIgnoresFutureDatedCache(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_ = json.NewEncoder(w).Encode(map[string]string{
			"tag_name": "v0.4.0",
			"html_url": "https://github.com/openclaw/gitcrawl/releases/tag/v0.4.0",
		})
	}))
	defer server.Close()
	oldAPI := GitHubAPI
	GitHubAPI = server.URL
	defer func() { GitHubAPI = oldAPI }()

	now := time.Date(2026, 5, 17, 10, 0, 0, 0, time.UTC)
	cacheDir := t.TempDir()
	path := filepath.Join(cacheDir, "releasecheck", "gitcrawl.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cacheFile{
		SourceSHA256:  fmt.Sprintf("%x", sha256.Sum256([]byte(releaseEndpoint("openclaw", "gitcrawl")))),
		CheckedAt:     now.Add(time.Hour),
		LatestVersion: "v0.3.9",
		LatestURL:     "https://example.invalid/stale",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Check(context.Background(), Options{
		AppName:        "gitcrawl",
		Owner:          "openclaw",
		Repo:           "gitcrawl",
		CurrentVersion: "v0.3.2",
		CacheDir:       cacheDir,
		Now:            func() time.Time { return now },
		Client:         server.Client(),
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if result.FromCache || result.LatestVersion != "v0.4.0" {
		t.Fatalf("result = %+v", result)
	}
	if requests != 1 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestCheckSkipsDevelopmentVersions(t *testing.T) {
	for _, version := range []string{"dev", "ci", "0.0.0-dev", "v0.4.0-dirty"} {
		t.Run(version, func(t *testing.T) {
			result, err := Check(context.Background(), Options{
				AppName:        "gitcrawl",
				Owner:          "openclaw",
				Repo:           "gitcrawl",
				CurrentVersion: version,
				CacheDir:       t.TempDir(),
			})
			if !errors.Is(err, ErrSkipped) {
				t.Fatalf("err = %v", err)
			}
			if !result.Skipped || result.Reason != "development version" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestNotifyWritesOnlyWhenAllowedAndOutdated(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unexpected cache miss")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	oldAPI := GitHubAPI
	GitHubAPI = server.URL
	t.Cleanup(func() { GitHubAPI = oldAPI })
	cacheDir := t.TempDir()
	cache := cacheFile{
		SourceSHA256:  fmt.Sprintf("%x", sha256.Sum256([]byte(releaseEndpoint("openclaw", "discrawl")))),
		CheckedAt:     time.Now(),
		LatestVersion: "v0.9.0",
		LatestURL:     "https://github.com/openclaw/discrawl/releases/tag/v0.9.0",
	}
	data, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cacheDir, "releasecheck", "discrawl.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	var stderr strings.Builder
	result, err := Notify(context.Background(), NotifyOptions{
		Options: Options{
			AppName:        "discrawl",
			Owner:          "openclaw",
			Repo:           "discrawl",
			CurrentVersion: "v0.8.0",
			CacheDir:       cacheDir,
		},
		Stderr:      &stderr,
		InstallHint: "brew upgrade openclaw/tap/discrawl",
		IsTerminal:  true,
		Getenv:      func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if !result.UpdateAvailable || !strings.Contains(stderr.String(), "discrawl: new version available: v0.8.0 -> v0.9.0") {
		t.Fatalf("result=%+v stderr=%q", result, stderr.String())
	}
	if !strings.Contains(stderr.String(), "brew upgrade openclaw/tap/discrawl") {
		t.Fatalf("missing install hint: %q", stderr.String())
	}
}

func TestNotifySuppressesReleaseCheckErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	oldAPI := GitHubAPI
	GitHubAPI = server.URL
	defer func() { GitHubAPI = oldAPI }()

	var stderr strings.Builder
	result, err := Notify(context.Background(), NotifyOptions{
		Options: Options{
			AppName:        "discrawl",
			Owner:          "openclaw",
			Repo:           "discrawl",
			CurrentVersion: "v0.8.0",
			CacheDir:       t.TempDir(),
			Client:         server.Client(),
		},
		Stderr:     &stderr,
		IsTerminal: true,
		Getenv:     func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if !result.Skipped || !strings.Contains(result.Reason, "github returned 503") {
		t.Fatalf("result = %+v", result)
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestShouldNotify(t *testing.T) {
	tests := []struct {
		name string
		opts NotifyOptions
		want bool
	}{
		{name: "interactive", opts: NotifyOptions{IsTerminal: true}, want: true},
		{name: "json", opts: NotifyOptions{JSONOutput: true, IsTerminal: true}},
		{name: "not terminal", opts: NotifyOptions{IsTerminal: false}},
		{name: "ci", opts: NotifyOptions{IsTerminal: true, Getenv: func(key string) string {
			if key == "CI" {
				return "true"
			}
			return ""
		}}},
		{name: "global disabled", opts: NotifyOptions{IsTerminal: true, Getenv: func(key string) string {
			if key == "CRAWLKIT_NO_UPDATE_CHECK" {
				return "1"
			}
			return ""
		}}},
		{name: "app disabled", opts: NotifyOptions{Options: Options{AppName: "gitcrawl"}, IsTerminal: true, Getenv: func(key string) string {
			if key == "GITCRAWL_NO_UPDATE_CHECK" {
				return "1"
			}
			return ""
		}}},
		{name: "metadata", opts: NotifyOptions{IsTerminal: true, Args: []string{"metadata"}}},
		{name: "check-update", opts: NotifyOptions{IsTerminal: true, Args: []string{"check-update"}}},
		{name: "json flag", opts: NotifyOptions{IsTerminal: true, Args: []string{"status", "--json"}}},
		{name: "json flag value", opts: NotifyOptions{IsTerminal: true, Args: []string{"status", "--json=true"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.opts.Getenv == nil {
				tt.opts.Getenv = func(string) string { return "" }
			}
			if ok, _ := ShouldNotify(tt.opts); ok != tt.want {
				t.Fatalf("ShouldNotify = %v, want %v", ok, tt.want)
			}
		})
	}
}

func TestStderrIsTerminalRejectsPipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	previous := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = previous }()
	if StderrIsTerminal() {
		t.Fatal("stderr pipe reported as a terminal")
	}
}

func TestVersionLess(t *testing.T) {
	tests := []struct {
		current string
		latest  string
		want    bool
	}{
		{"v0.3.2", "v0.4.0", true},
		{"0.9.0", "v0.9.0", false},
		{"v1.10.0", "v1.9.9", false},
		{"v1.0.0-rc.1", "v1.0.0", true},
		{"v1.0.0", "v1.0.0-rc.1", false},
		{"v1.0.0-rc.1", "v1.0.0-rc.2", true},
		{"dev", "v1.0.0", false},
		{"v99999999999999999999", "v100000000000000000000", true},
		{"v1.0-rc.99999999999999999999", "v1.0-rc.100000000000000000000", true},
		{"v1.0-99999999999999999999", "v1.0-1beta", true},
		{"v1.0-1", "v1.0--1", true},
		{"v1.0--1", "v1.0-1", false},
		{"01.02.00", "1.2", false},
		{"1.2", "01.02.00", false},
		{"v1.2-rc.99999999999999999998", "v01.02.00-rc.99999999999999999999", true},
	}
	for _, tt := range tests {
		if got := versionLess(tt.current, tt.latest); got != tt.want {
			t.Errorf("versionLess(%q, %q) = %v, want %v", tt.current, tt.latest, got, tt.want)
		}
	}
}

func TestStatusText(t *testing.T) {
	upToDate := StatusText("gitcrawl", "", Result{CurrentVersion: "v1.0.0"})
	if !strings.Contains(upToDate, "gitcrawl: up to date (v1.0.0)") {
		t.Fatalf("upToDate = %q", upToDate)
	}
	skipped := StatusText("gitcrawl", "", Result{Skipped: true, Reason: "development version"})
	if !strings.Contains(skipped, "update check skipped: development version") {
		t.Fatalf("skipped = %q", skipped)
	}
}

func TestReleaseCacheRequiresMatchingSource(t *testing.T) {
	tags := map[string]string{
		"/repos/first/one/releases/latest": "v2", "/repos/second/one/releases/latest": "v3",
		"/repos/second/two/releases/latest": "v4", "/another-api/repos/second/two/releases/latest": "v5",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(latestRelease{TagName: tags[r.URL.Path], HTMLURL: r.URL.Path})
	}))
	defer server.Close()
	savedAPI := GitHubAPI
	t.Cleanup(func() { GitHubAPI = savedAPI })
	GitHubAPI = server.URL
	opts := Options{AppName: "fixture", Owner: "first", Repo: "one", CacheDir: t.TempDir(), CurrentVersion: "v1", Client: server.Client()}
	now := time.Now()
	opts.Now = func() time.Time { return now }
	writeCache(opts, cacheFile{CheckedAt: now, LatestVersion: "v100"})
	legacy, ok := readCache(opts)
	if !ok || !legacy.CheckedAt.Equal(now) || legacy.LatestVersion != "v100" || legacy.SourceSHA256 != "" {
		t.Fatalf("legacy cache record = %+v, ok = %v", legacy, ok)
	}
	for _, tc := range []struct{ owner, repo, version string }{
		{"first", "one", "v2"}, {"second", "one", "v3"}, {"second", "two", "v4"},
	} {
		opts.Owner, opts.Repo = tc.owner, tc.repo
		got, err := Check(t.Context(), opts)
		if err != nil || got.FromCache || got.LatestVersion != tc.version {
			t.Fatalf("check %s/%s = %+v, %v", tc.owner, tc.repo, got, err)
		}
		opts.CurrentVersion = tc.version
		got, err = Check(t.Context(), opts)
		if err != nil || !got.FromCache || got.UpdateAvailable || got.LatestVersion != tc.version {
			t.Fatalf("repeat check = %+v, %v", got, err)
		}
	}
	GitHubAPI = server.URL + "/another-api"

	got, err := Check(t.Context(), opts)
	if err != nil || got.FromCache || got.LatestVersion != "v5" {
		t.Fatalf("changed API = %+v, %v", got, err)
	}
}

func TestCachePathUsesOnlySingleComponentNames(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"nested/name", "../name", "dir/../../name", filepath.Join(dir, "name")} {
		if got := cacheFilename(Options{AppName: name, CacheDir: dir}); got != "" {
			t.Errorf("cache path accepted non-local app name %q", name)
		}
		if got := cacheFilename(Options{Repo: name, CacheDir: dir}); got != "" {
			t.Errorf("cache path accepted non-local repository fallback %q", name)
		}
	}
	want := "app-name.json"
	if got := cacheFilename(Options{AppName: " app-name ", CacheDir: dir}); got != want {
		t.Errorf("cache path = %q, want %q", got, want)
	}
}

func TestReleaseCachePublishesCompleteRecords(t *testing.T) {
	opts := Options{AppName: "fixture", CacheDir: t.TempDir()}
	old := cacheFile{CheckedAt: time.Unix(1, 0).UTC(), LatestVersion: "v1"}
	next := cacheFile{CheckedAt: time.Unix(2, 0).UTC(), LatestVersion: "v2"}
	writeCache(opts, old)
	path := filepath.Join(opts.CacheDir, "releasecheck", "fixture.json")
	prior := filepath.Join(opts.CacheDir, "prior.json")
	if err := os.Link(path, prior); err != nil {
		t.Skipf("filesystem requires hard-link support: %v", err)
	}
	writeCache(opts, next)
	previous, err := os.Open(prior)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	var held cacheFile
	if err := json.NewDecoder(previous).Decode(&held); err != nil || held.LatestVersion != "v1" {
		t.Fatalf("previous reader saw %q, %v", held.LatestVersion, err)
	}
	if got, ok := readCache(opts); !ok || got.LatestVersion != "v2" {
		t.Fatalf("new reader saw %q, ok=%v", got.LatestVersion, ok)
	}
}

func TestCacheKeepsLiteralDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX trailing-space path")
	}
	root := t.TempDir()
	path := filepath.Join(root, "cache ")
	opts := Options{AppName: "fixture", CacheDir: path}
	writeCache(opts, cacheFile{CheckedAt: time.Unix(1, 0), LatestVersion: "v1"})
	if _, err := os.Stat(filepath.Join(path, "releasecheck", "fixture.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "cache")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("modified adjacent directory: %v", err)
	}
}

func TestCacheSkipsAmbiguousWindowsDirectories(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows path aliases")
	}
	root := t.TempDir()
	canonical := Options{AppName: "fixture", CacheDir: filepath.Join(root, "cache", "nested")}
	record := cacheFile{CheckedAt: time.Unix(1, 0), LatestVersion: "original"}
	writeCache(canonical, record)
	for _, spelling := range []string{"cache ", "cache."} {
		opts := canonical
		opts.CacheDir = filepath.Join(root, spelling, "nested")
		if _, ok := readCache(opts); ok {
			t.Fatalf("read neighboring cache through %q", spelling)
		}
		writeCache(opts, cacheFile{CheckedAt: record.CheckedAt, LatestVersion: "replacement"})
		if got, ok := readCache(canonical); !ok || got.LatestVersion != record.LatestVersion {
			t.Fatalf("neighbor changed through %q: %#v", spelling, got)
		}
	}
}

func TestCacheAcceptsWindowsDriveRelativeDotPaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive-relative paths")
	}
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	volume := filepath.VolumeName(nested)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("requires a drive-letter temporary directory")
	}
	for _, tc := range []struct{ spelling, directory string }{
		{volume + `.\cache`, filepath.Join(nested, "cache")},
		{volume + `..\cache`, filepath.Join(root, "cache")},
	} {
		opts := Options{AppName: "fixture", CacheDir: tc.spelling}
		writeCache(opts, cacheFile{CheckedAt: time.Unix(1, 0), LatestVersion: tc.spelling})
		opts.CacheDir = tc.directory
		if got, ok := readCache(opts); !ok || got.LatestVersion != tc.spelling {
			t.Fatalf("drive-relative cache %q not found in %q", tc.spelling, tc.directory)
		}
	}
}
