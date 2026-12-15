package releasecheck

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
)

const (
	DefaultInterval = 24 * time.Hour
)

var GitHubAPI = "https://api.github.com"

var ErrSkipped = errors.New("release check skipped")

type Options struct {
	AppName        string
	Owner          string
	Repo           string
	CurrentVersion string
	CacheDir       string
	Interval       time.Duration
	Force          bool
	Client         *http.Client
	Now            func() time.Time
}

type NotifyOptions struct {
	Options
	Stderr      io.Writer
	InstallHint string
	Args        []string
	JSONOutput  bool
	IsTerminal  bool
	Getenv      func(string) string
}

type Result struct {
	CheckedAt       time.Time `json:"checked_at"`
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version,omitempty"`
	LatestURL       string    `json:"latest_url,omitempty"`
	UpdateAvailable bool      `json:"update_available"`
	FromCache       bool      `json:"from_cache"`
	Skipped         bool      `json:"skipped,omitempty"`
	Reason          string    `json:"reason,omitempty"`
}

type cacheFile struct {
	SourceSHA256  string    `json:"source_sha256,omitempty"`
	CheckedAt     time.Time `json:"checked_at"`
	LatestVersion string    `json:"latest_version"`
	LatestURL     string    `json:"latest_url"`
}

type latestRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
}

func Check(ctx context.Context, opts Options) (Result, error) {
	opts = normalizeOptions(opts)
	current := normalizeVersion(opts.CurrentVersion)
	result := Result{
		CheckedAt:      opts.Now(),
		CurrentVersion: current,
	}
	if opts.AppName == "" || opts.Owner == "" || opts.Repo == "" {
		result.Skipped = true
		result.Reason = "missing release check metadata"
		return result, ErrSkipped
	}
	lowerCurrent := strings.ToLower(current)
	if current == "" || lowerCurrent == "dev" || lowerCurrent == "ci" || strings.Contains(lowerCurrent, "dev") || strings.Contains(lowerCurrent, "dirty") {
		result.Skipped = true
		result.Reason = "development version"
		return result, ErrSkipped
	}

	endpoint := releaseEndpoint(opts.Owner, opts.Repo)
	source := fmt.Sprintf("%x", sha256.Sum256([]byte(endpoint)))
	if !opts.Force {
		if cached, ok := readCache(opts); ok && cached.SourceSHA256 == source {
			age := opts.Now().Sub(cached.CheckedAt)
			if age >= 0 && age < opts.Interval {
				result.CheckedAt = cached.CheckedAt
				result.LatestVersion = normalizeVersion(cached.LatestVersion)
				result.LatestURL = cached.LatestURL
				result.FromCache = true
				result.UpdateAvailable = versionLess(current, result.LatestVersion)
				return result, nil
			}
		}
	}

	latest, err := fetchLatest(ctx, opts, endpoint)
	if err != nil {
		return result, err
	}
	result.CheckedAt = opts.Now()
	result.LatestVersion = normalizeVersion(latest.TagName)
	result.LatestURL = latest.HTMLURL
	result.UpdateAvailable = versionLess(current, result.LatestVersion)
	writeCache(opts, cacheFile{
		SourceSHA256:  source,
		CheckedAt:     result.CheckedAt,
		LatestVersion: result.LatestVersion,
		LatestURL:     result.LatestURL,
	})
	return result, nil
}

func Notify(ctx context.Context, opts NotifyOptions) (Result, error) {
	if ok, reason := ShouldNotify(opts); !ok {
		result := Result{
			CheckedAt:      normalizeOptions(opts.Options).Now(),
			CurrentVersion: normalizeVersion(opts.CurrentVersion),
			Skipped:        true,
			Reason:         reason,
		}
		return result, ErrSkipped
	}
	result, err := Check(ctx, opts.Options)
	if err != nil {
		if !result.Skipped {
			result.Skipped = true
			result.Reason = err.Error()
		}
		return result, nil
	}
	if result.UpdateAvailable && opts.Stderr != nil {
		_, _ = io.WriteString(opts.Stderr, Notice(opts.AppName, opts.InstallHint, result))
	}
	return result, nil
}

func ShouldNotify(opts NotifyOptions) (bool, string) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if opts.JSONOutput {
		return false, "json output"
	}
	if !opts.IsTerminal {
		return false, "stderr is not a terminal"
	}
	if envTruthy(getenv("CI")) {
		return false, "ci environment"
	}
	if envTruthy(getenv("CRAWLKIT_NO_UPDATE_CHECK")) {
		return false, "disabled by CRAWLKIT_NO_UPDATE_CHECK"
	}
	prefix := envPrefix(opts.AppName)
	if prefix != "" && envTruthy(getenv(prefix+"_NO_UPDATE_CHECK")) {
		return false, "disabled by " + prefix + "_NO_UPDATE_CHECK"
	}
	if len(opts.Args) > 0 && (opts.Args[0] == "metadata" || opts.Args[0] == "check-update") {
		return false, opts.Args[0] + " command"
	}
	for _, arg := range opts.Args {
		if arg == "--json" || strings.HasPrefix(arg, "--json=") {
			return false, "json output"
		}
	}
	return true, ""
}

func StderrIsTerminal() bool {
	return isatty.IsTerminal(os.Stderr.Fd()) || isatty.IsCygwinTerminal(os.Stderr.Fd())
}

func Notice(appName, installHint string, result Result) string {
	app := strings.TrimSpace(appName)
	if app == "" {
		app = "app"
	}
	current := displayVersion(result.CurrentVersion)
	latest := displayVersion(result.LatestVersion)
	var b strings.Builder
	fmt.Fprintf(&b, "%s: new version available: %s -> %s\n", app, current, latest)
	if strings.TrimSpace(installHint) != "" {
		fmt.Fprintf(&b, "upgrade: %s\n", strings.TrimSpace(installHint))
	} else if strings.TrimSpace(result.LatestURL) != "" {
		fmt.Fprintf(&b, "release: %s\n", strings.TrimSpace(result.LatestURL))
	}
	return b.String()
}

func StatusText(appName, installHint string, result Result) string {
	if result.UpdateAvailable {
		return Notice(appName, installHint, result)
	}
	app := strings.TrimSpace(appName)
	if app == "" {
		app = "app"
	}
	if result.Skipped {
		return fmt.Sprintf("%s: update check skipped: %s\n", app, result.Reason)
	}
	return fmt.Sprintf("%s: up to date (%s)\n", app, displayVersion(result.CurrentVersion))
}

func normalizeOptions(opts Options) Options {
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval
	}
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return opts
}

func releaseEndpoint(owner, repo string) string {
	return fmt.Sprintf("%s/repos/%s/%s/releases/latest", GitHubAPI, owner, repo)
}

func fetchLatest(ctx context.Context, opts Options, url string) (latestRelease, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return latestRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", opts.AppName+" releasecheck")
	resp, err := opts.Client.Do(req)
	if err != nil {
		return latestRelease{}, fmt.Errorf("check latest %s/%s release: %w", opts.Owner, opts.Repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return latestRelease{}, fmt.Errorf("check latest %s/%s release: github returned %s", opts.Owner, opts.Repo, resp.Status)
	}
	var latest latestRelease
	if err := json.NewDecoder(resp.Body).Decode(&latest); err != nil {
		return latestRelease{}, fmt.Errorf("parse latest %s/%s release: %w", opts.Owner, opts.Repo, err)
	}
	if strings.TrimSpace(latest.TagName) == "" {
		return latestRelease{}, fmt.Errorf("latest %s/%s release has no tag", opts.Owner, opts.Repo)
	}
	return latest, nil
}

func readCache(opts Options) (cacheFile, bool) {
	root, leaf, err := openCache(opts, false)
	if err != nil {
		return cacheFile{}, false
	}
	defer root.Close()
	info, err := root.Lstat(leaf)
	if err != nil || !info.Mode().IsRegular() {
		return cacheFile{}, false
	}
	data, err := root.ReadFile(leaf)
	if err != nil {
		return cacheFile{}, false
	}
	var cached cacheFile
	if err := json.Unmarshal(data, &cached); err != nil || cached.CheckedAt.IsZero() {
		return cacheFile{}, false
	}
	return cached, true
}

func writeCache(opts Options, cached cacheFile) {
	root, leaf, err := openCache(opts, true)
	if err != nil {
		return
	}
	defer root.Close()
	data, err := json.MarshalIndent(cached, "", "  ")
	if err != nil {
		return
	}
	tmp := ".release-" + rand.Text() + ".tmp"
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	defer root.Remove(tmp)
	_, err = file.Write(append(data, '\n'))
	closeErr := file.Close()
	if err == nil && closeErr == nil {
		_ = root.Rename(tmp, leaf)
	}
}

func openCache(opts Options, create bool) (*os.Root, string, error) {
	leaf := cacheFilename(opts)
	if leaf == "" || strings.TrimSpace(opts.CacheDir) == "" {
		return nil, "", errors.New("release cache disabled")
	}
	if runtime.GOOS == "windows" {
		path := opts.CacheDir
		if volume := filepath.VolumeName(path); len(volume) == 2 && volume[1] == ':' {
			path = path[2:]
		}
		for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
			if part != "." && part != ".." && (strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ")) {
				return nil, "", errors.New("ambiguous Windows release cache directory")
			}
		}
	}
	if create {
		if err := os.MkdirAll(opts.CacheDir, 0755); err != nil {
			return nil, "", err
		}
	}
	base, err := os.OpenRoot(opts.CacheDir)
	if err != nil {
		return nil, "", err
	}
	defer base.Close()
	if create {
		if err := base.Mkdir("releasecheck", 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	dir, err := base.OpenRoot("releasecheck")
	return dir, leaf, err
}

func cacheFilename(opts Options) string {
	name := strings.TrimSpace(opts.AppName)
	if name == "" {
		name = strings.TrimSpace(opts.Repo)
	}
	leaf := name + ".json"
	if name == "" || !filepath.IsLocal(leaf) || filepath.Base(leaf) != leaf {
		return ""
	}
	return leaf
}

func versionLess(current, latest string) bool {
	curParts, curPre, curOK := versionParts(current)
	latParts, latPre, latOK := versionParts(latest)
	if !curOK || !latOK {
		return false
	}
	for i := 0; i < 3; i++ {
		if order := compareDigits(curParts[i], latParts[i]); order != 0 {
			return order < 0
		}
	}
	if curPre == latPre {
		return false
	}
	if curPre == "" {
		return false
	}
	if latPre == "" {
		return true
	}
	return prereleaseLess(curPre, latPre)
}

var versionRE = regexp.MustCompile(`(?i)^v?([0-9]+)(?:\.([0-9]+))?(?:\.([0-9]+))?(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

func versionParts(v string) ([3]string, string, bool) {
	match := versionRE.FindStringSubmatch(strings.TrimSpace(v))
	if match == nil {
		return [3]string{}, "", false
	}
	return [3]string{match[1], match[2], match[3]}, match[4], true
}

// Drop leading zeros and treat missing core components as zero. Comparing digit counts avoids a machine-dependent version limit.
func compareDigits(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if order := cmp.Compare(len(a), len(b)); order != 0 {
		return order
	}
	return strings.Compare(a, b)
}

func numericIdentifier(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func prereleaseLess(current, latest string) bool {
	curParts := strings.Split(current, ".")
	latParts := strings.Split(latest, ".")
	for i := 0; i < len(curParts) && i < len(latParts); i++ {
		curNum := numericIdentifier(curParts[i])
		latNum := numericIdentifier(latParts[i])
		switch {
		case curNum && latNum:
			if order := compareDigits(curParts[i], latParts[i]); order != 0 {
				return order < 0
			}
		case curNum:
			return true
		case latNum:
			return false
		default:
			if curParts[i] != latParts[i] {
				return curParts[i] < latParts[i]
			}
		}
	}
	return len(curParts) < len(latParts)
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "version ")
	return strings.TrimPrefix(v, "Version ")
}

func displayVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "unknown"
	}
	return v
}

func envTruthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func envPrefix(appName string) string {
	appName = strings.ToUpper(strings.TrimSpace(appName))
	appName = strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, appName)
	return strings.Trim(appName, "_")
}
