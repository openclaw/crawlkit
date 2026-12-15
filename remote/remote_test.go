package remote

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type tokenProviderFunc func(context.Context) (string, error)

func (f tokenProviderFunc) Token(ctx context.Context) (string, error) {
	return f(ctx)
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type marshalerProbe struct {
	called *bool
}

func (probe marshalerProbe) MarshalJSON() ([]byte, error) {
	*probe.called = true
	return bytes.Repeat([]byte("x"), int(maxSQLiteMutableBundleManifestBytes)*2), nil
}

type appendOnWrite struct {
	dst      io.Writer
	path     string
	tail     []byte
	appended bool
	written  int64
}

func (writer *appendOnWrite) Write(p []byte) (int, error) {
	n, err := writer.dst.Write(p)
	writer.written += int64(n)
	if err != nil || writer.appended {
		return n, err
	}
	writer.appended = true
	file, openErr := os.OpenFile(writer.path, os.O_WRONLY|os.O_APPEND, 0)
	if openErr != nil {
		return n, openErr
	}
	_, writeErr := file.Write(writer.tail)
	closeErr := file.Close()
	if writeErr != nil {
		return n, writeErr
	}
	return n, closeErr
}

func TestConfigNormalizeAndEnabled(t *testing.T) {
	cfg := Config{Mode: " Cloud ", Endpoint: "https://remote.test/", Archive: " gitcrawl/openclaw ", Auth: AuthConfig{TokenSource: " Env "}}
	cfg.Normalize()
	if cfg.Mode != ModeCloud || cfg.Endpoint != "https://remote.test" || cfg.Archive != "gitcrawl/openclaw" {
		t.Fatalf("normalized config = %#v", cfg)
	}
	if cfg.TokenEnv != DefaultTokenEnv {
		t.Fatalf("token env = %q", cfg.TokenEnv)
	}
	if !cfg.Enabled() {
		t.Fatal("cloud mode should be enabled")
	}
	cfg.Mode = ModeGit
	if cfg.Enabled() {
		t.Fatal("git mode should not be cloud-enabled")
	}
}

func TestEnvTokenProvider(t *testing.T) {
	t.Setenv("CRAWL_REMOTE_TEST_TOKEN", " tok ")
	token, err := EnvTokenProvider{Name: "CRAWL_REMOTE_TEST_TOKEN"}.Token(context.Background())
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if token != "tok" {
		t.Fatalf("token = %q", token)
	}
	_, err = EnvTokenProvider{Name: "CRAWL_REMOTE_MISSING_TOKEN"}.Token(context.Background())
	if !errors.Is(err, ErrMissingToken) {
		t.Fatalf("missing token err = %v", err)
	}
}

func TestClientQuerySendsBearerAndEscapedArchive(t *testing.T) {
	var sawAuth string
	var sawPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("authorization")
		sawPath = r.URL.EscapedPath()
		var req QueryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if req.App != "gitcrawl" || req.Archive != "gitcrawl/openclaw__openclaw" ||
			req.Name != "gitcrawl.threads.search" || req.SnapshotID != strings.Repeat("a", 64) {
			t.Errorf("request = %#v", req)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(QueryResult{
			Columns: []string{"number", "title"},
			Rows:    [][]any{{float64(1), "remote"}},
			Stats: QueryStats{
				SnapshotID:       strings.Repeat("a", 64),
				CoverageComplete: true,
				SchemaVersion:    8,
				ObservationOrder: "observation-order",
				NextCursor:       "cursor-2",
			},
			Snapshot: &ArchiveSnapshot{
				ID:           strings.Repeat("a", 64),
				SourceSHA256: strings.Repeat("a", 64),
				PublishedAt:  "2026-07-12T08:00:00Z",
			},
		})
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret"), UserAgent: "test-agent"})
	result, err := client.Query(context.Background(), "gitcrawl", "gitcrawl/openclaw__openclaw", QueryRequest{
		Name:       "gitcrawl.threads.search",
		SnapshotID: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if sawAuth != "Bearer secret" {
		t.Fatalf("auth = %q", sawAuth)
	}
	if !strings.Contains(sawPath, "gitcrawl%2Fopenclaw__openclaw") {
		t.Fatalf("path did not escape archive slash: %q", sawPath)
	}
	if len(result.Rows) != 1 || result.Columns[0] != "number" {
		t.Fatalf("result = %#v", result)
	}
	if result.Snapshot == nil || result.Snapshot.ID != strings.Repeat("a", 64) {
		t.Fatalf("snapshot = %#v", result.Snapshot)
	}
	if result.Stats.SnapshotID != result.Snapshot.ID || result.Stats.NextCursor != "cursor-2" {
		t.Fatalf("stats = %#v", result.Stats)
	}
}

func TestClientRejectsBearerTokenOverRemoteHTTP(t *testing.T) {
	_, err := NewClient(Options{Endpoint: "http://remote.example", TokenProvider: StaticToken("secret")})
	if err == nil {
		t.Fatal("expected plaintext remote auth error")
	}
	if !strings.Contains(err.Error(), "bearer auth over http") {
		t.Fatalf("err = %v", err)
	}
}

func TestClientPublishStatusForSnapshotUsesEncodedQuery(t *testing.T) {
	const snapshotID = "immutable id/+?&"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.EscapedPath(), "/v1/apps/gitcrawl/archives/gitcrawl%2Fopenclaw/publish-status"; got != want {
			t.Errorf("path = %q, want %q", got, want)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if got, want := r.URL.RawQuery, "snapshot_id=immutable+id%2F%2B%3F%26"; got != want {
			t.Errorf("query = %q, want %q", got, want)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if got := r.URL.Query().Get("snapshot_id"); got != snapshotID {
			t.Errorf("snapshot id = %q, want %q", got, snapshotID)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(PublisherStatus{
			App:      "gitcrawl",
			Archive:  "gitcrawl/openclaw",
			Snapshot: &ArchiveSnapshot{ID: snapshotID},
		})
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	status, err := client.PublishStatusForSnapshot(
		context.Background(),
		" gitcrawl ",
		" gitcrawl/openclaw ",
		" "+snapshotID+" ",
	)
	if err != nil {
		t.Fatalf("publish status for snapshot: %v", err)
	}
	if status.Snapshot == nil || status.Snapshot.ID != snapshotID {
		t.Fatalf("publish status = %#v", status)
	}
}

func TestClientPublishStatusForSnapshotRejectsBlankIDBeforeRequest(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests++
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	_, err := client.PublishStatusForSnapshot(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw",
		" \t\n",
	)
	if err == nil || !strings.Contains(err.Error(), "snapshot id is required") {
		t.Fatalf("publish status error = %v", err)
	}
	if requests != 0 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestClientPublishStatusForSnapshotReturnsRemoteError(t *testing.T) {
	const snapshotID = "missing/snapshot"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("snapshot_id"); got != snapshotID {
			t.Errorf("snapshot id = %q, want %q", got, snapshotID)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":    "snapshot_mismatch",
			"message": "requested snapshot is not complete",
		})
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	_, err := client.PublishStatusForSnapshot(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw",
		snapshotID,
	)
	var remoteErr *Error
	if !errors.As(err, &remoteErr) ||
		remoteErr.Status != http.StatusConflict ||
		remoteErr.Code != "snapshot_mismatch" {
		t.Fatalf("publish status error = %#v", err)
	}
}

func TestClientPublishStatusForSnapshotRejectsIgnoredScope(t *testing.T) {
	requestedSnapshotID := strings.Repeat("a", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("snapshot_id"); got != requestedSnapshotID {
			t.Errorf("snapshot id = %q, want %q", got, requestedSnapshotID)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(PublisherStatus{
			App:      "gitcrawl",
			Archive:  "gitcrawl/openclaw",
			Snapshot: &ArchiveSnapshot{ID: strings.Repeat("b", 64)},
		})
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	_, err := client.PublishStatusForSnapshot(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw",
		requestedSnapshotID,
	)
	if err == nil || !strings.Contains(err.Error(), "publish status returned snapshot") {
		t.Fatalf("publish status error = %v", err)
	}
}

func TestClientPublishStatusForSnapshotRejectsWrongRoute(t *testing.T) {
	snapshotID := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name    string
		app     string
		archive string
	}{
		{
			name:    "app",
			app:     "discrawl",
			archive: "gitcrawl/openclaw",
		},
		{
			name:    "archive",
			app:     "gitcrawl",
			archive: "gitcrawl/other",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.URL.Query().Get("snapshot_id"); got != snapshotID {
					t.Errorf("snapshot id = %q, want %q", got, snapshotID)
					http.Error(w, "invalid test request", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(PublisherStatus{
					App:      tc.app,
					Archive:  tc.archive,
					Snapshot: &ArchiveSnapshot{ID: snapshotID},
				})
			}))
			defer server.Close()

			client := newTestClient(t, Options{
				Endpoint:      server.URL,
				TokenProvider: StaticToken("secret"),
			})
			_, err := client.PublishStatusForSnapshot(
				context.Background(),
				" gitcrawl ",
				" gitcrawl/openclaw ",
				snapshotID,
			)
			if err == nil || !strings.Contains(err.Error(), "publish status returned route") {
				t.Fatalf("publish status error = %v", err)
			}
		})
	}
}

func TestClientPublishStatusForSnapshotRejectsMissingSnapshot(t *testing.T) {
	requestedSnapshotID := strings.Repeat("a", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("snapshot_id"); got != requestedSnapshotID {
			t.Errorf("snapshot id = %q, want %q", got, requestedSnapshotID)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(PublisherStatus{
			App:     "gitcrawl",
			Archive: "gitcrawl/openclaw",
		})
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	_, err := client.PublishStatusForSnapshot(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw",
		requestedSnapshotID,
	)
	if err == nil || !strings.Contains(err.Error(), "did not return requested snapshot") {
		t.Fatalf("publish status error = %v", err)
	}
}

func TestClientArchiveOperations(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.EscapedPath())
		if r.URL.Path != "/v1/auth/github/start" && r.URL.Path != "/v1/auth/github/poll" && r.Header.Get("authorization") != "Bearer secret" {
			t.Errorf("auth = %q", r.Header.Get("authorization"))
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/archives":
			_ = json.NewEncoder(w).Encode(map[string]any{"archives": []Archive{{
				ID:  "arch-1",
				App: "gitcrawl",
				Snapshot: &ArchiveSnapshot{
					ID:           strings.Repeat("b", 64),
					Capabilities: []string{"gitcrawl.observation-order.v1"},
				},
			}}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/publish-status"):
			_ = json.NewEncoder(w).Encode(PublisherStatus{
				App:              "gitcrawl",
				Archive:          "gitcrawl/openclaw",
				ActiveSnapshotID: strings.Repeat("b", 64),
				CoverageComplete: true,
				Snapshot: &ArchiveSnapshot{
					ID:           strings.Repeat("b", 64),
					Capabilities: []string{"gitcrawl.observation-order.v1"},
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status"):
			_ = json.NewEncoder(w).Encode(Status{
				App:                "gitcrawl",
				Archive:            "gitcrawl/openclaw",
				Mode:               ModeCloud,
				SchemaVersion:      8,
				SnapshotMode:       "snapshot",
				SnapshotCutoverAt:  "2026-07-12T08:00:00Z",
				ActiveSnapshotID:   strings.Repeat("a", 64),
				SourceSyncAt:       "2026-07-12T07:55:00Z",
				DatasetGeneratedAt: "2026-07-12T07:56:00Z",
				CoverageComplete:   true,
				Datasets: []DatasetCoverage{{
					Dataset:  "threads",
					RowCount: 10,
					Complete: true,
				}},
				Snapshot: &ArchiveSnapshot{
					ID:           strings.Repeat("a", 64),
					Capabilities: []string{"gitcrawl.observation-order.v1"},
				},
				Publish: &ArchivePublish{Status: "complete"},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/batch-read"):
			var body struct {
				Requests []QueryRequest `json:"requests"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode batch-read: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if len(body.Requests) != 1 || body.Requests[0].App != "gitcrawl" || body.Requests[0].Archive != "gitcrawl/openclaw" {
				t.Errorf("batch request = %#v", body.Requests)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []QueryResult{{Columns: []string{"id"}, Rows: [][]any{{"1"}}}}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/ingest"):
			var req IngestRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode ingest: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if req.Manifest.App != "gitcrawl" || req.Manifest.Archive != "gitcrawl/openclaw" {
				t.Errorf("ingest manifest = %#v", req.Manifest)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if req.Manifest.SnapshotID != strings.Repeat("b", 64) || req.Manifest.SourceSHA256 != strings.Repeat("b", 64) {
				t.Errorf("ingest snapshot manifest = %#v", req.Manifest)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if req.MutationToken != "generation-1" {
				t.Errorf("mutation token = %q", req.MutationToken)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if len(req.Rows) == 0 {
				_ = json.NewEncoder(w).Encode(IngestResult{RunID: "run-1", Table: req.Table, ResetIncomplete: true, ResetDeleted: 10000})
				return
			}
			_ = json.NewEncoder(w).Encode(IngestResult{
				RunID:         "run-1",
				Table:         req.Table,
				SnapshotID:    req.Manifest.SnapshotID,
				MutationToken: req.MutationToken,
				RowsAccepted:  int64(len(req.Rows)),
				Complete:      req.Final,
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cutover"):
			var body struct {
				SnapshotID string `json:"snapshot_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode cutover: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(CutoverResult{
				Archive:      "gitcrawl/openclaw",
				SnapshotID:   body.SnapshotID,
				SnapshotMode: "explicit",
				CutoverAt:    "2026-07-12T08:00:00Z",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/github/start":
			var req LoginStartRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode login start: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if req.PollSecretHash != "hash" {
				t.Errorf("poll secret hash = %q", req.PollSecretHash)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(LoginStartResult{LoginID: "login-1", URL: "https://login.example"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/github/poll":
			var req LoginPollRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode login poll: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if req.LoginID != "login-1" || req.PollSecret != "secret" {
				t.Errorf("login poll request = %#v", req)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(LoginPollResult{Status: "complete", Token: "session-token"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret"), UserAgent: "test-agent"})
	archives, err := client.Archives(context.Background())
	if err != nil {
		t.Fatalf("archives: %v", err)
	}
	if len(archives) != 1 || archives[0].ID != "arch-1" || archives[0].Snapshot == nil ||
		!slices.Contains(archives[0].Snapshot.Capabilities, "gitcrawl.observation-order.v1") {
		t.Fatalf("archives = %#v", archives)
	}
	status, err := client.Status(context.Background(), "gitcrawl", "gitcrawl/openclaw")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Mode != ModeCloud || status.Snapshot == nil || status.Publish == nil ||
		status.ActiveSnapshotID == "" || !status.CoverageComplete || len(status.Datasets) != 1 ||
		!slices.Contains(status.Snapshot.Capabilities, "gitcrawl.observation-order.v1") {
		t.Fatalf("status = %#v", status)
	}
	publishStatus, err := client.PublishStatus(context.Background(), "gitcrawl", "gitcrawl/openclaw")
	if err != nil {
		t.Fatalf("publish status: %v", err)
	}
	if publishStatus.ActiveSnapshotID == status.ActiveSnapshotID ||
		publishStatus.Snapshot == nil ||
		publishStatus.Snapshot.ID != strings.Repeat("b", 64) ||
		publishStatus.CoverageComplete != true {
		t.Fatalf("publish status = %#v, reader status = %#v", publishStatus, status)
	}
	results, err := client.BatchRead(context.Background(), "gitcrawl", "gitcrawl/openclaw", []QueryRequest{{Name: "threads"}})
	if err != nil {
		t.Fatalf("batch read: %v", err)
	}
	if len(results) != 1 || results[0].Columns[0] != "id" {
		t.Fatalf("batch results = %#v", results)
	}
	manifest := IngestManifest{
		SnapshotID:   strings.Repeat("b", 64),
		SourceSHA256: strings.Repeat("b", 64),
	}
	ingest, err := client.Ingest(context.Background(), "gitcrawl", "gitcrawl/openclaw", IngestRequest{
		Manifest:      manifest,
		Table:         "threads",
		Rows:          [][]any{{"1"}},
		MutationToken: "generation-1",
		Final:         true,
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if !ingest.Complete || ingest.RowsAccepted != 1 || ingest.SnapshotID != manifest.SnapshotID ||
		ingest.MutationToken != "generation-1" {
		t.Fatalf("ingest result = %#v", ingest)
	}
	reset, err := client.Ingest(context.Background(), "gitcrawl", "gitcrawl/openclaw", IngestRequest{
		Manifest:      manifest,
		Table:         "threads",
		Rows:          [][]any{},
		MutationToken: "generation-1",
	})
	if err != nil {
		t.Fatalf("reset ingest: %v", err)
	}
	if !reset.ResetIncomplete || reset.ResetDeleted != 10000 {
		t.Fatalf("reset result = %#v", reset)
	}
	cutover, err := client.Cutover(context.Background(), "gitcrawl", "gitcrawl/openclaw", manifest.SnapshotID)
	if err != nil {
		t.Fatalf("cutover: %v", err)
	}
	if cutover.Archive != "gitcrawl/openclaw" ||
		cutover.SnapshotID != manifest.SnapshotID ||
		cutover.SnapshotMode != "explicit" {
		t.Fatalf("cutover result = %#v", cutover)
	}
	start, err := client.StartGitHubLogin(context.Background(), "hash")
	if err != nil {
		t.Fatalf("start login: %v", err)
	}
	if start.LoginID != "login-1" {
		t.Fatalf("start = %#v", start)
	}
	poll, err := client.PollGitHubLogin(context.Background(), "login-1", "secret")
	if err != nil {
		t.Fatalf("poll login: %v", err)
	}
	if poll.Status != "complete" || poll.Token != "session-token" {
		t.Fatalf("poll = %#v", poll)
	}
	if len(requests) != 9 {
		t.Fatalf("requests = %#v", requests)
	}
	if !slices.Contains(
		requests,
		"GET /v1/apps/gitcrawl/archives/gitcrawl%2Fopenclaw/publish-status",
	) {
		t.Fatalf("publisher status request missing: %#v", requests)
	}
}

func TestClientUploadSQLiteSendsRawBodyAndMetadata(t *testing.T) {
	var sawAuth string
	var sawPath string
	var sawContentType string
	var sawLength int64
	var sawSHA string
	var sawSchema string
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("authorization")
		sawPath = r.URL.EscapedPath()
		sawContentType = r.Header.Get("content-type")
		sawLength = r.ContentLength
		sawSHA = r.Header.Get("x-crawl-content-sha256")
		sawSchema = r.Header.Get("x-crawl-schema-name")
		bytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		body = string(bytes)
		_ = json.NewEncoder(w).Encode(SQLiteUploadResult{
			App:      "gitcrawl",
			Archive:  "gitcrawl/openclaw__openclaw",
			Complete: true,
			Object:   &SQLiteObject{Key: "gitcrawl/gitcrawl%2Fopenclaw__openclaw/sqlite/current.db", Size: int64(len(bytes)), SHA256: sawSHA},
		})
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret"), UserAgent: "test-agent"})
	result, err := client.UploadSQLite(context.Background(), "gitcrawl", "gitcrawl/openclaw__openclaw", SQLiteUploadRequest{
		Body:          strings.NewReader("SQLite bytes"),
		Size:          int64(len("SQLite bytes")),
		ContentSHA256: "abc123",
		SchemaName:    "gitcrawl-cloud-v1",
		SchemaVersion: 1,
		SchemaHash:    "gitcrawl-cloud-v1",
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if sawAuth != "Bearer secret" {
		t.Fatalf("auth = %q", sawAuth)
	}
	if !strings.Contains(sawPath, "gitcrawl%2Fopenclaw__openclaw") || !strings.HasSuffix(sawPath, "/sqlite") {
		t.Fatalf("path = %q", sawPath)
	}
	if sawContentType != "application/vnd.sqlite3" {
		t.Fatalf("content-type = %q", sawContentType)
	}
	if sawLength != int64(len("SQLite bytes")) || body != "SQLite bytes" {
		t.Fatalf("body len/body = %d/%q", sawLength, body)
	}
	if sawSHA != "abc123" || sawSchema != "gitcrawl-cloud-v1" {
		t.Fatalf("metadata sha/schema = %q/%q", sawSHA, sawSchema)
	}
	if result.Object == nil || result.Object.Size != int64(len("SQLite bytes")) {
		t.Fatalf("result = %#v", result)
	}
}

func TestBuildGzipSQLiteBundlePreservesCurrentKeyLayout(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "archive.db")
	payload := strings.Repeat("SQLite format 3\n", 100)
	generatedAt := time.Date(2026, time.July, 12, 8, 0, 0, 123, time.UTC)
	if err := os.WriteFile(source, []byte(payload), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	bundle, err := BuildGzipSQLiteBundle(context.Background(), SQLiteBundleBuildOptions{
		App:         "gitcrawl",
		Archive:     "gitcrawl/openclaw__openclaw",
		SourcePath:  source,
		WorkDir:     dir,
		ChunkSize:   64,
		GeneratedAt: generatedAt,
		Counts:      map[string]int64{"threads": 3},
	})
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	defer bundle.Cleanup()
	if bundle.Manifest.Format != SQLiteGzipChunkedBundleFormat {
		t.Fatalf("format = %q", bundle.Manifest.Format)
	}
	if bundle.Manifest.Compression.Algorithm != SQLiteGzipCompression {
		t.Fatalf("compression = %#v", bundle.Manifest.Compression)
	}
	if bundle.Manifest.Object.Size != int64(len(payload)) || bundle.Manifest.Object.SHA256 == "" {
		t.Fatalf("object = %#v", bundle.Manifest.Object)
	}
	if bundle.Manifest.SnapshotID != "" {
		t.Fatalf("snapshot id = %q", bundle.Manifest.SnapshotID)
	}
	if got, want := bundle.Manifest.GeneratedAt, generatedAt.Format(time.RFC3339Nano); got != want {
		t.Fatalf("generated_at = %q, want %q", got, want)
	}
	if bundle.Manifest.Object.Key != SQLiteObjectKey("gitcrawl", "gitcrawl/openclaw__openclaw") {
		t.Fatalf("object key = %q", bundle.Manifest.Object.Key)
	}
	if bundle.Manifest.CompressedObject.Key != SQLiteCompressedObjectKey("gitcrawl", "gitcrawl/openclaw__openclaw") {
		t.Fatalf("compressed object key = %q", bundle.Manifest.CompressedObject.Key)
	}
	if bundle.Manifest.CompressedObject.Size <= 0 || bundle.Manifest.CompressedObject.SHA256 == "" {
		t.Fatalf("compressed object = %#v", bundle.Manifest.CompressedObject)
	}
	if len(bundle.Parts) < 1 || len(bundle.Manifest.Parts) != len(bundle.Parts) {
		t.Fatalf("parts = %#v manifest=%#v", bundle.Parts, bundle.Manifest.Parts)
	}
	var compressed strings.Builder
	for _, part := range bundle.Parts {
		bytes, err := os.ReadFile(part.Path)
		if err != nil {
			t.Fatalf("read part: %v", err)
		}
		compressed.Write(bytes)
		if part.Key != SQLiteBundlePartKey("gitcrawl", "gitcrawl/openclaw__openclaw", part.Index) {
			t.Fatalf("part key = %q", part.Key)
		}
	}
	assertSQLiteBundlePayload(t, compressed.String(), payload)
}

func TestDefaultSQLiteBundleChunkSizeMatchesRemoteUploadLimit(t *testing.T) {
	if got, want := DefaultSQLiteBundleChunkSize, int64(256*1024*1024); got != want {
		t.Fatalf("legacy sqlite bundle chunk size = %d, want %d", got, want)
	}
	if got, want := DefaultMutableSQLiteBundleChunkSize, int64(64*1024*1024); got != want {
		t.Fatalf("default sqlite bundle chunk size = %d, want %d", got, want)
	}
	if got, want := sqliteBundleChunkSize(0, false), int64(64*1024*1024); got != want {
		t.Fatalf("implicit mutable sqlite bundle chunk size = %d, want %d", got, want)
	}
	if got, want := sqliteBundleChunkSize(0, true), int64(256*1024*1024); got != want {
		t.Fatalf("implicit snapshot sqlite bundle chunk size = %d, want released %d", got, want)
	}
	if got, want := sqliteBundleChunkSize(32*1024*1024, true), int64(32*1024*1024); got != want {
		t.Fatalf("explicit snapshot sqlite bundle chunk size = %d, want %d", got, want)
	}
	if got, want := sqliteBundleChunkSize(DefaultSQLiteBundleChunkSize, true), int64(256*1024*1024); got != want {
		t.Fatalf("legacy explicit snapshot sqlite bundle chunk size = %d, want %d", got, want)
	}
	if got, want := sqliteBundleChunkSize(DefaultSQLiteBundleChunkSize, false), int64(256*1024*1024); got != want {
		t.Fatalf("legacy explicit mutable sqlite bundle chunk size = %d, want %d", got, want)
	}
}

type failingBundleCloser struct {
	io.Writer
	err   error
	calls int
}

func (f *failingBundleCloser) Close() error {
	f.calls++
	return f.err
}

func TestCompressedBundleCloseErrors(t *testing.T) {
	closeErr := errors.New("close failed")
	copyErr := errors.New("copy failed")
	for _, tc := range []struct {
		name   string
		copier sqliteBundleSourceCopy
		want   error
	}{
		{"close", copyWithContext, closeErr},
		{"copy", func(context.Context, io.Writer, io.Reader) (int64, error) { return 0, copyErr }, copyErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &failingBundleCloser{Writer: io.Discard, err: closeErr}
			hash, n, err := writeCompressedBundle(t.Context(), strings.NewReader("archive"), out, gzip.DefaultCompression, 1024, errors.New("limit"), tc.copier)
			if !errors.Is(err, tc.want) || hash != "" || n != 0 || out.calls != 1 {
				t.Fatalf("hash %q, bytes %d, close calls %d, error %v", hash, n, out.calls, err)
			}
		})
	}
}

func TestSQLiteBundleWorkDirSurvivesWorkingDirectoryChange(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(context.Context, SQLiteBundleBuildOptions) (SQLiteBundleBuild, error)
	}{
		{"mutable", BuildGzipSQLiteBundle},
		{"snapshot", BuildSnapshotGzipSQLiteBundle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			t.Chdir(base)
			if err := os.Mkdir("work", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("archive.db", []byte("nonempty archive"), 0o600); err != nil {
				t.Fatal(err)
			}
			bundle, err := tc.build(t.Context(), SQLiteBundleBuildOptions{App: "example", Archive: "archive",
				SourcePath: "archive.db", WorkDir: "work", ChunkSize: 7})
			if err != nil {
				t.Fatal(err)
			}
			defer bundle.Cleanup()
			t.Chdir(t.TempDir())
			compressed, err := os.ReadFile(bundle.CompressedPath)
			if err != nil {
				t.Error(err)
			}
			var parts []byte
			for _, part := range bundle.Parts {
				data, err := os.ReadFile(part.Path)
				if err != nil {
					t.Fatal(err)
				}
				parts = append(parts, data...)
			}
			if !bytes.Equal(parts, compressed) || len(parts) == 0 {
				t.Fatal("parts did not reconstruct the compressed file")
			}
			bundle.Cleanup()
			if entries, err := os.ReadDir(filepath.Join(base, "work")); err != nil || len(entries) != 0 {
				t.Errorf("cleanup left %d entries: %v", len(entries), err)
			}
		})
	}
}

func TestSQLiteBundleUsesLiteralWorkDirectory(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("POSIX parent components")
	}
	base := t.TempDir()
	child := filepath.Join(base, "actual", "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	if err := os.Symlink(child, "link"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("archive.db", []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, err := BuildGzipSQLiteBundle(t.Context(), SQLiteBundleBuildOptions{
		App: "example", Archive: "archive", SourcePath: "archive.db", WorkDir: "link/..",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Cleanup()
	got, err := os.Stat(filepath.Dir(filepath.Dir(bundle.CompressedPath)))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(filepath.Dir(child))
	if err != nil || !os.SameFile(got, want) {
		t.Fatalf("work directory resolved to %s: %v", bundle.CompressedPath, err)
	}
}

func TestBuildSQLiteBundleOwnsCounts(t *testing.T) {
	source := filepath.Join(t.TempDir(), "archive.db")
	if err := os.WriteFile(source, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		build func(context.Context, SQLiteBundleBuildOptions) (SQLiteBundleBuild, error)
	}{
		{"mutable", BuildGzipSQLiteBundle},
		{"snapshot", BuildSnapshotGzipSQLiteBundle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, counts := range []map[string]int64{nil, {}, {"rows": 5, "pages": 2}} {
				bundle, err := tc.build(context.Background(), SQLiteBundleBuildOptions{
					App: "example", Archive: "archive", SourcePath: source, WorkDir: t.TempDir(), Counts: counts,
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(bundle.Cleanup)
				got := bundle.Manifest.Counts
				want := maps.Clone(counts)
				if counts != nil {
					counts["rows"] = 8
					delete(counts, "pages")
				}
				if (got == nil) != (want == nil) || !maps.Equal(got, want) {
					t.Fatalf("built counts = %v, want %v (nil = %t)", got, want, want == nil)
				}
				if got != nil {
					got["files"] = 3
					if _, ok := counts["files"]; ok {
						t.Fatal("editing the manifest changed the build options")
					}
				}
			}
		})
	}
}

func TestBuildSQLiteBundlesRejectEmptySources(t *testing.T) {
	source := filepath.Join(t.TempDir(), "archive.db")
	if err := os.WriteFile(source, nil, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	for _, tc := range []struct {
		name  string
		build func(context.Context, SQLiteBundleBuildOptions) (SQLiteBundleBuild, error)
	}{
		{name: "mutable", build: BuildGzipSQLiteBundle},
		{name: "snapshot", build: BuildSnapshotGzipSQLiteBundle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			_, err := tc.build(context.Background(), SQLiteBundleBuildOptions{
				App:        "gitcrawl",
				Archive:    "gitcrawl/openclaw__openclaw",
				SourcePath: source,
				WorkDir:    workDir,
			})
			if err == nil || !strings.Contains(err.Error(), "object size must be positive") {
				t.Fatalf("build err = %v", err)
			}
			entries, readErr := os.ReadDir(workDir)
			if readErr != nil {
				t.Fatalf("read work dir: %v", readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("bundle temp files created for empty source: %#v", entries)
			}
		})
	}
}

func TestValidateSQLiteBundleSourceSizeBounds(t *testing.T) {
	for _, snapshotScoped := range []bool{false, true} {
		for _, size := range []int64{-1, 0} {
			if err := validateSQLiteBundleSourceSize(size, snapshotScoped); err == nil {
				t.Fatalf("validate size %d snapshot=%t succeeded", size, snapshotScoped)
			}
		}
	}
	for _, size := range []int64{1, maxSQLiteBundleObjectSize} {
		for _, snapshotScoped := range []bool{false, true} {
			if err := validateSQLiteBundleSourceSize(size, snapshotScoped); err != nil {
				t.Fatalf("validate size %d snapshot=%t: %v", size, snapshotScoped, err)
			}
		}
	}
	if err := validateSQLiteBundleSourceSize(maxSQLiteBundleObjectSize+1, false); err != nil {
		t.Fatalf("validate legacy mutable size: %v", err)
	}
	if err := validateSQLiteBundleSourceSize(maxSQLiteBundleObjectSize+1, true); err == nil {
		t.Fatal("oversized snapshot source succeeded")
	}
}

func TestBuildGzipSQLiteBundleRejectsSourceDriftAndCleansArtifacts(t *testing.T) {
	payload := bytes.Repeat([]byte("sqlite-source-block-"), 512)
	for _, tc := range []struct {
		name          string
		skipOnWindows bool
		mutate        func(path string) error
	}{
		{
			name: "truncate",
			mutate: func(path string) error {
				return os.Truncate(path, int64(len(payload)/2))
			},
		},
		{
			name: "append",
			mutate: func(path string) error {
				file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					return err
				}
				if _, err := file.Write([]byte("appended")); err != nil {
					_ = file.Close()
					return err
				}
				return file.Close()
			},
		},
		{
			name: "same-size-rewrite",
			mutate: func(path string) error {
				return os.WriteFile(path, bytes.Repeat([]byte("x"), len(payload)), 0o600)
			},
		},
		{
			name:          "replacement",
			skipOnWindows: true,
			mutate: func(path string) error {
				replacement := path + ".replacement"
				if err := os.WriteFile(
					replacement,
					bytes.Repeat([]byte("r"), len(payload)),
					0o600,
				); err != nil {
					return err
				}
				if err := os.Remove(path); err != nil {
					return err
				}
				return os.Rename(replacement, path)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipOnWindows && runtime.GOOS == "windows" {
				t.Skip("Windows does not atomically replace an open file path")
			}
			sourceDir := t.TempDir()
			sourcePath := filepath.Join(sourceDir, "archive.db")
			if err := os.WriteFile(sourcePath, payload, 0o600); err != nil {
				t.Fatalf("write source: %v", err)
			}
			workDir := t.TempDir()
			mutated := false
			copySource := func(
				ctx context.Context,
				dst io.Writer,
				src io.Reader,
			) (int64, error) {
				first := make([]byte, 64)
				n, readErr := src.Read(first)
				var written int64
				if n > 0 {
					count, err := dst.Write(first[:n])
					written += int64(count)
					if err != nil {
						return written, err
					}
					if count != n {
						return written, io.ErrShortWrite
					}
				}
				if !mutated {
					mutated = true
					if err := tc.mutate(sourcePath); err != nil {
						return written, fmt.Errorf("mutate source: %w", err)
					}
				}
				if readErr == io.EOF {
					return written, nil
				}
				if readErr != nil {
					return written, readErr
				}
				rest, err := copyWithContext(ctx, dst, src)
				return written + rest, err
			}
			_, err := buildGzipSQLiteBundleWithSourceCopy(
				context.Background(),
				SQLiteBundleBuildOptions{
					App:              "gitcrawl",
					Archive:          "gitcrawl/openclaw__openclaw",
					SourcePath:       sourcePath,
					WorkDir:          workDir,
					ChunkSize:        64 * 1024,
					CompressionLevel: gzip.NoCompression,
				},
				true,
				sqliteBundleBuildLimits{
					maxCompressedSize: maxSQLiteBundleCompressedSize,
					maxParts:          maxSQLiteBundleParts,
				},
				copySource,
			)
			if err == nil || !strings.Contains(err.Error(), "source changed during bundle construction") {
				t.Fatalf("build error = %v", err)
			}
			entries, readErr := os.ReadDir(workDir)
			if readErr != nil {
				t.Fatalf("read work dir: %v", readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("partial bundle artifacts remain: %#v", entries)
			}
			if err := os.Rename(sourcePath, sourcePath+".closed"); err != nil {
				t.Fatalf("source remained open after failed build: %v", err)
			}
		})
	}
}

func TestBuildGzipSQLiteBundleBoundsGrowingSourceReads(t *testing.T) {
	payload := bytes.Repeat([]byte("sqlite-source-block-"), 4096)
	sourcePath := filepath.Join(t.TempDir(), "archive.db")
	if err := os.WriteFile(sourcePath, payload, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	tail := bytes.Repeat([]byte("appended-tail"), 256*1024)
	var copied int64
	copySource := func(
		ctx context.Context,
		dst io.Writer,
		src io.Reader,
	) (int64, error) {
		first := make([]byte, 1)
		n, err := src.Read(first)
		if n > 0 {
			written, writeErr := dst.Write(first[:n])
			copied += int64(written)
			if writeErr != nil {
				return copied, writeErr
			}
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return copied, err
		}
		file, err := os.OpenFile(sourcePath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return copied, err
		}
		if _, err := file.Write(tail); err != nil {
			_ = file.Close()
			return copied, err
		}
		if err := file.Close(); err != nil {
			return copied, err
		}
		rest, err := copyWithContext(ctx, dst, src)
		copied += rest
		return copied, err
	}

	_, err := buildGzipSQLiteBundleWithSourceCopy(
		context.Background(),
		SQLiteBundleBuildOptions{
			App:              "gitcrawl",
			Archive:          "gitcrawl/openclaw__openclaw",
			SourcePath:       sourcePath,
			WorkDir:          t.TempDir(),
			ChunkSize:        64 * 1024,
			CompressionLevel: gzip.NoCompression,
		},
		true,
		sqliteBundleBuildLimits{
			maxCompressedSize: maxSQLiteBundleCompressedSize,
			maxParts:          maxSQLiteBundleParts,
		},
		copySource,
	)
	if err == nil || !strings.Contains(err.Error(), "source changed during bundle construction") {
		t.Fatalf("build error = %v", err)
	}
	if copied != int64(len(payload))+1 {
		t.Fatalf("source bytes read = %d, want declared size plus one", copied)
	}
}

func TestBuildGzipSQLiteBundleRejectsBoundedOutputAndCleansPartialArtifacts(t *testing.T) {
	sourceDir := t.TempDir()
	source := filepath.Join(sourceDir, "archive.db")
	payload := make([]byte, 4096)
	for offset := 0; offset < len(payload); offset += sha256.Size {
		sum := sha256.Sum256([]byte(fmt.Sprintf("sqlite-bundle-block-%d", offset)))
		copy(payload[offset:], sum[:])
	}
	if err := os.WriteFile(source, payload, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	for _, tc := range []struct {
		name      string
		limits    sqliteBundleBuildLimits
		chunkSize int64
		wantErr   string
	}{
		{
			name: "compressed-total",
			limits: sqliteBundleBuildLimits{
				maxCompressedSize: 256,
				maxParts:          8,
			},
			chunkSize: 128,
			wantErr:   "compressed sqlite bundle exceeds 256 bytes",
		},
		{
			name: "part-count",
			limits: sqliteBundleBuildLimits{
				maxCompressedSize: 4096,
				maxParts:          2,
			},
			chunkSize: 128,
			wantErr:   "requires more than 2 parts",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			_, err := buildGzipSQLiteBundleWithLimits(
				context.Background(),
				SQLiteBundleBuildOptions{
					App:              "gitcrawl",
					Archive:          "gitcrawl/openclaw__openclaw",
					SourcePath:       source,
					WorkDir:          workDir,
					ChunkSize:        tc.chunkSize,
					CompressionLevel: gzip.NoCompression,
				},
				false,
				tc.limits,
			)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("build err = %v, want %q", err, tc.wantErr)
			}
			entries, readErr := os.ReadDir(workDir)
			if readErr != nil {
				t.Fatalf("read work dir: %v", readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("partial bundle artifacts remain: %#v", entries)
			}
		})
	}
}

func TestBuildGzipSQLiteBundlePreservesLegacyMutablePartCounts(t *testing.T) {
	source := filepath.Join(t.TempDir(), "archive.db")
	payload := make([]byte, 4096)
	for offset := 0; offset < len(payload); offset += sha256.Size {
		sum := sha256.Sum256([]byte(fmt.Sprintf("legacy-mutable-block-%d", offset)))
		copy(payload[offset:], sum[:])
	}
	if err := os.WriteFile(source, payload, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	opts := SQLiteBundleBuildOptions{
		App:              "gitcrawl",
		Archive:          "gitcrawl/openclaw__openclaw",
		SourcePath:       source,
		WorkDir:          t.TempDir(),
		ChunkSize:        128,
		CompressionLevel: gzip.NoCompression,
	}
	mutable, err := BuildGzipSQLiteBundle(context.Background(), opts)
	if err != nil {
		t.Fatalf("build legacy mutable bundle: %v", err)
	}
	defer mutable.Cleanup()
	if len(mutable.Parts) <= maxSQLiteBundleParts {
		t.Fatalf("mutable parts = %d, want more than %d", len(mutable.Parts), maxSQLiteBundleParts)
	}

	opts.WorkDir = t.TempDir()
	_, err = BuildSnapshotGzipSQLiteBundle(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "requires more than 8 parts") {
		t.Fatalf("snapshot build error = %v", err)
	}
}

func TestSplitBundlePartsRejectsPartOverflowBeforeCreatingFiles(t *testing.T) {
	dir := t.TempDir()
	compressedPath := filepath.Join(dir, "current.db.gz")
	if err := os.WriteFile(compressedPath, make([]byte, 257), 0o600); err != nil {
		t.Fatalf("write compressed fixture: %v", err)
	}
	_, err := splitBundleParts(
		context.Background(),
		compressedPath,
		dir,
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		"",
		128,
		sqliteBundleBuildLimits{maxCompressedSize: 1024, maxParts: 2},
	)
	if err == nil || !strings.Contains(err.Error(), "requires 3 parts, maximum is 2") {
		t.Fatalf("split err = %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "current.db.gz.part-*"))
	if err != nil {
		t.Fatalf("glob parts: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("unexpected partial parts: %#v", matches)
	}
}

func TestSQLiteBundleInitialPartsCapacityIsBounded(t *testing.T) {
	for _, tc := range []struct {
		partCount int64
		want      int
	}{
		{partCount: -1, want: 0},
		{partCount: 0, want: 0},
		{partCount: 1, want: 1},
		{partCount: maxSQLiteBundleInitialPartsCapacity, want: maxSQLiteBundleInitialPartsCapacity},
		{partCount: maxSQLiteBundleInitialPartsCapacity + 1, want: maxSQLiteBundleInitialPartsCapacity},
		{partCount: 1 << 40, want: maxSQLiteBundleInitialPartsCapacity},
	} {
		if got := sqliteBundleInitialPartsCapacity(tc.partCount); got != tc.want {
			t.Fatalf("capacity(%d) = %d, want %d", tc.partCount, got, tc.want)
		}
	}
}

func TestBuildSQLiteBundlesScopeChunkLimitToSnapshots(t *testing.T) {
	source := filepath.Join(t.TempDir(), "archive.db")
	if err := os.WriteFile(source, []byte("sqlite"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	mutable, err := BuildGzipSQLiteBundle(context.Background(), SQLiteBundleBuildOptions{
		App:        "gitcrawl",
		Archive:    "gitcrawl/openclaw__openclaw",
		SourcePath: source,
		WorkDir:    t.TempDir(),
		ChunkSize:  DefaultSQLiteBundleChunkSize + 1,
	})
	if err != nil {
		t.Fatalf("build legacy mutable bundle: %v", err)
	}
	mutable.Cleanup()

	workDir := t.TempDir()
	_, err = BuildSnapshotGzipSQLiteBundle(context.Background(), SQLiteBundleBuildOptions{
		App:        "gitcrawl",
		Archive:    "gitcrawl/openclaw__openclaw",
		SourcePath: source,
		WorkDir:    workDir,
		ChunkSize:  DefaultSQLiteBundleChunkSize + 1,
	})
	if err == nil || !strings.Contains(err.Error(), "chunk size must not exceed") {
		t.Fatalf("snapshot build err = %v", err)
	}
	entries, readErr := os.ReadDir(workDir)
	if readErr != nil {
		t.Fatalf("read work dir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("bundle temp files created before validation: %#v", entries)
	}
}

func TestBuildSnapshotGzipSQLiteBundlePreservesReleasedImplicitRepresentation(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "archive.db")
	payload := make([]byte, 1024*1024)
	for i := range payload {
		payload[i] = byte((i*31 + i/7) % 251)
	}
	if err := os.WriteFile(source, payload, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	build := func(t *testing.T, chunkSize int64) SQLiteBundleBuild {
		t.Helper()
		bundle, err := BuildSnapshotGzipSQLiteBundle(context.Background(), SQLiteBundleBuildOptions{
			App:         "gitcrawl",
			Archive:     "gitcrawl/openclaw__openclaw",
			SourcePath:  source,
			WorkDir:     dir,
			ChunkSize:   chunkSize,
			ContentType: "application/vnd.sqlite3",
		})
		if err != nil {
			t.Fatalf("build snapshot bundle: %v", err)
		}
		t.Cleanup(bundle.Cleanup)
		return bundle
	}
	implicit := build(t, 0)
	released := build(t, 256*1024*1024)
	implicitManifest, err := json.Marshal(implicit.Manifest)
	if err != nil {
		t.Fatalf("marshal implicit manifest: %v", err)
	}
	releasedManifest, err := json.Marshal(released.Manifest)
	if err != nil {
		t.Fatalf("marshal released manifest: %v", err)
	}
	if !bytes.Equal(implicitManifest, releasedManifest) {
		t.Fatalf(
			"implicit snapshot representation changed:\nimplicit: %s\nreleased: %s",
			implicitManifest,
			releasedManifest,
		)
	}
	if len(implicit.Parts) != len(released.Parts) {
		t.Fatalf("part counts differ: implicit=%d released=%d", len(implicit.Parts), len(released.Parts))
	}
	for index := range implicit.Parts {
		implicitPart, err := os.ReadFile(implicit.Parts[index].Path)
		if err != nil {
			t.Fatalf("read implicit part %d: %v", index, err)
		}
		releasedPart, err := os.ReadFile(released.Parts[index].Path)
		if err != nil {
			t.Fatalf("read released part %d: %v", index, err)
		}
		if implicit.Parts[index].SQLiteBundlePart != released.Parts[index].SQLiteBundlePart ||
			!bytes.Equal(implicitPart, releasedPart) {
			t.Fatalf("snapshot part %d changed across the default upgrade", index)
		}
	}
}

func TestBuildSnapshotGzipSQLiteBundleUsesSnapshotKeyLayout(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "archive.db")
	payload := strings.Repeat("SQLite format 3\n", 100)
	if err := os.WriteFile(source, []byte(payload), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	bundle, err := BuildSnapshotGzipSQLiteBundle(context.Background(), SQLiteBundleBuildOptions{
		App:        "gitcrawl",
		Archive:    "gitcrawl/openclaw__openclaw",
		SourcePath: source,
		WorkDir:    dir,
		ChunkSize:  64,
		Counts:     map[string]int64{"threads": 3},
	})
	if err != nil {
		t.Fatalf("build snapshot bundle: %v", err)
	}
	defer bundle.Cleanup()
	if bundle.Manifest.SnapshotID == "" || bundle.Manifest.SnapshotID != bundle.Manifest.Object.SHA256 {
		t.Fatalf("snapshot id = %q object sha = %q", bundle.Manifest.SnapshotID, bundle.Manifest.Object.SHA256)
	}
	if bundle.Manifest.Object.Key != SQLiteSnapshotObjectKey(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		bundle.Manifest.SnapshotID,
	) {
		t.Fatalf("object key = %q", bundle.Manifest.Object.Key)
	}
	if bundle.Manifest.CompressedObject.Key != SQLiteSnapshotCompressedObjectKey(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		bundle.Manifest.SnapshotID,
		bundle.Manifest.CompressedObject.SHA256,
	) {
		t.Fatalf("compressed object key = %q", bundle.Manifest.CompressedObject.Key)
	}
	var compressed strings.Builder
	for _, part := range bundle.Parts {
		bytes, err := os.ReadFile(part.Path)
		if err != nil {
			t.Fatalf("read part: %v", err)
		}
		compressed.Write(bytes)
		if part.Key != SQLiteSnapshotBundlePartKey(
			"gitcrawl",
			"gitcrawl/openclaw__openclaw",
			bundle.Manifest.SnapshotID,
			part.SHA256,
			part.Index,
		) {
			t.Fatalf("part key = %q", part.Key)
		}
	}
	decompressed := assertSQLiteBundlePayload(t, compressed.String(), payload)
	if got, want := bundle.Manifest.SnapshotID, fmt.Sprintf("%x", sha256.Sum256(decompressed)); got != want {
		t.Fatalf("snapshot id = %q, want digest of compressed source bytes %q", got, want)
	}
}

func TestBuildSnapshotGzipSQLiteBundleIsDeterministicAcrossGeneratedAt(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "archive.db")
	payload := strings.Repeat("deterministic snapshot payload\n", 256)
	if err := os.WriteFile(source, []byte(payload), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	build := func(t *testing.T, generatedAt time.Time) SQLiteBundleBuild {
		t.Helper()
		bundle, err := BuildSnapshotGzipSQLiteBundle(context.Background(), SQLiteBundleBuildOptions{
			App:              "gitcrawl",
			Archive:          "gitcrawl/openclaw__openclaw",
			SourcePath:       source,
			WorkDir:          dir,
			CompressionLevel: gzip.BestCompression,
			ChunkSize:        128,
			GeneratedAt:      generatedAt,
			ContentType:      "application/vnd.sqlite3",
			Privacy:          map[string]any{"scrubbed": true, "policy": "public-only"},
			Counts:           map[string]int64{"threads": 256},
		})
		if err != nil {
			t.Fatalf("build snapshot bundle: %v", err)
		}
		t.Cleanup(bundle.Cleanup)
		return bundle
	}
	first := build(t, time.Date(2026, time.July, 12, 8, 0, 0, 0, time.UTC))
	second := build(t, time.Date(2036, time.July, 12, 8, 0, 0, 0, time.UTC))
	if first.Manifest.GeneratedAt != "" || second.Manifest.GeneratedAt != "" {
		t.Fatalf("snapshot generated_at must be omitted: first=%q second=%q", first.Manifest.GeneratedAt, second.Manifest.GeneratedAt)
	}
	firstManifest, err := json.Marshal(first.Manifest)
	if err != nil {
		t.Fatalf("marshal first manifest: %v", err)
	}
	secondManifest, err := json.Marshal(second.Manifest)
	if err != nil {
		t.Fatalf("marshal second manifest: %v", err)
	}
	if !bytes.Equal(firstManifest, secondManifest) {
		t.Fatalf("snapshot manifests differ:\nfirst:  %s\nsecond: %s", firstManifest, secondManifest)
	}
	firstManifestKey := SQLiteSnapshotBundleManifestKey(first.Manifest.App, first.Manifest.Archive, first.Manifest.SnapshotID)
	secondManifestKey := SQLiteSnapshotBundleManifestKey(second.Manifest.App, second.Manifest.Archive, second.Manifest.SnapshotID)
	if firstManifestKey != secondManifestKey {
		t.Fatalf("manifest keys differ: first=%q second=%q", firstManifestKey, secondManifestKey)
	}
	firstCompressed, err := os.ReadFile(first.CompressedPath)
	if err != nil {
		t.Fatalf("read first compressed object: %v", err)
	}
	secondCompressed, err := os.ReadFile(second.CompressedPath)
	if err != nil {
		t.Fatalf("read second compressed object: %v", err)
	}
	if !bytes.Equal(firstCompressed, secondCompressed) {
		t.Fatal("compressed snapshot objects differ")
	}
	if len(first.Parts) != len(second.Parts) {
		t.Fatalf("part counts differ: first=%d second=%d", len(first.Parts), len(second.Parts))
	}
	for i := range first.Parts {
		if first.Parts[i].SQLiteBundlePart != second.Parts[i].SQLiteBundlePart {
			t.Fatalf("part %d metadata differs: first=%#v second=%#v", i, first.Parts[i], second.Parts[i])
		}
		firstPart, err := os.ReadFile(first.Parts[i].Path)
		if err != nil {
			t.Fatalf("read first part %d: %v", i, err)
		}
		secondPart, err := os.ReadFile(second.Parts[i].Path)
		if err != nil {
			t.Fatalf("read second part %d: %v", i, err)
		}
		if !bytes.Equal(firstPart, secondPart) {
			t.Fatalf("part %d bytes differ", i)
		}
	}
}

func TestBuildSnapshotGzipSQLiteBundleRepresentationChangesConflictAtSourceManifestKey(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "archive.db")
	payload := make([]byte, 8192)
	for i := range payload {
		payload[i] = byte((i*31 + i/7) % 251)
	}
	if err := os.WriteFile(source, payload, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	build := func(t *testing.T, level int, chunkSize int64) SQLiteBundleBuild {
		t.Helper()
		bundle, err := BuildSnapshotGzipSQLiteBundle(context.Background(), SQLiteBundleBuildOptions{
			App:              "gitcrawl",
			Archive:          "gitcrawl/openclaw__openclaw",
			SourcePath:       source,
			WorkDir:          dir,
			CompressionLevel: level,
			ChunkSize:        chunkSize,
		})
		if err != nil {
			t.Fatalf("build snapshot bundle: %v", err)
		}
		t.Cleanup(bundle.Cleanup)
		return bundle
	}
	fastSmall := build(t, gzip.BestSpeed, 256)
	bestSmall := build(t, gzip.BestCompression, 256)
	fastLarge := build(t, gzip.BestSpeed, 1024)
	if fastSmall.Manifest.SnapshotID != bestSmall.Manifest.SnapshotID ||
		fastSmall.Manifest.SnapshotID != fastLarge.Manifest.SnapshotID {
		t.Fatalf("source snapshot ids differ")
	}
	if fastSmall.Manifest.Object.Key != bestSmall.Manifest.Object.Key ||
		fastSmall.Manifest.Object.Key != fastLarge.Manifest.Object.Key {
		t.Fatalf("source object keys differ")
	}
	manifestKey := func(bundle SQLiteBundleBuild) string {
		return SQLiteSnapshotBundleManifestKey(bundle.Manifest.App, bundle.Manifest.Archive, bundle.Manifest.SnapshotID)
	}
	if manifestKey(fastSmall) != manifestKey(bestSmall) ||
		manifestKey(fastSmall) != manifestKey(fastLarge) {
		t.Fatalf("representation variants must target one immutable source manifest key")
	}
	if fastSmall.Manifest.CompressedObject.Key == bestSmall.Manifest.CompressedObject.Key {
		t.Fatalf("compression variants share key %q", fastSmall.Manifest.CompressedObject.Key)
	}
	if fastSmall.Manifest.Parts[0].Key == fastLarge.Manifest.Parts[0].Key {
		t.Fatalf("chunk variants share first part key %q", fastSmall.Manifest.Parts[0].Key)
	}
	fastSmallManifest, err := json.Marshal(fastSmall.Manifest)
	if err != nil {
		t.Fatalf("marshal fast-small manifest: %v", err)
	}
	bestSmallManifest, err := json.Marshal(bestSmall.Manifest)
	if err != nil {
		t.Fatalf("marshal best-small manifest: %v", err)
	}
	fastLargeManifest, err := json.Marshal(fastLarge.Manifest)
	if err != nil {
		t.Fatalf("marshal fast-large manifest: %v", err)
	}
	if bytes.Equal(fastSmallManifest, bestSmallManifest) {
		t.Fatal("compression variants must produce conflicting immutable manifest bodies")
	}
	if bytes.Equal(fastSmallManifest, fastLargeManifest) {
		t.Fatal("chunk variants must produce conflicting immutable manifest bodies")
	}
}

func assertSQLiteBundlePayload(t *testing.T, compressed, payload string) []byte {
	t.Helper()
	reader, err := gzip.NewReader(strings.NewReader(compressed))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decompressed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if string(decompressed) != payload {
		t.Fatalf("decompressed payload mismatch")
	}
	return decompressed
}

func TestSQLiteBundleKeyLayouts(t *testing.T) {
	const (
		app           = "git crawl"
		archive       = "openclaw/crawlkit"
		snapshot      = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		compressedSHA = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		partSHA       = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	)
	if got, want := SQLiteObjectKey(app, archive), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/current.db"; got != want {
		t.Fatalf("object key = %q, want %q", got, want)
	}
	if got, want := SQLiteCompressedObjectKey(app, archive), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/current.db.gz"; got != want {
		t.Fatalf("compressed key = %q, want %q", got, want)
	}
	if got, want := SQLiteBundleManifestKey(app, archive), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/current.manifest.json"; got != want {
		t.Fatalf("manifest key = %q, want %q", got, want)
	}
	if got, want := SQLiteBundlePartKey(app, archive, 7), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/chunks/current.db.gz.part-0007"; got != want {
		t.Fatalf("part key = %q, want %q", got, want)
	}
	if got, want := SQLiteSnapshotObjectKey(app, archive, snapshot), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/snapshots/"+snapshot+"/archive.db"; got != want {
		t.Fatalf("snapshot object key = %q, want %q", got, want)
	}
	if got, want := SQLiteSnapshotCompressedObjectKey(app, archive, snapshot, compressedSHA), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/snapshots/"+snapshot+"/objects/"+compressedSHA+"/archive.db.gz"; got != want {
		t.Fatalf("snapshot compressed key = %q, want %q", got, want)
	}
	if got, want := SQLiteSnapshotBundleManifestKey(app, archive, snapshot), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/snapshots/"+snapshot+"/manifest.json"; got != want {
		t.Fatalf("snapshot manifest key = %q, want %q", got, want)
	}
	if got, want := SQLiteSnapshotBundlePartKey(app, archive, snapshot, partSHA, 7), "v1/git%20crawl/openclaw%2Fcrawlkit/sqlite/snapshots/"+snapshot+"/chunks/"+partSHA+"/archive.db.gz.part-0007"; got != want {
		t.Fatalf("snapshot part key = %q, want %q", got, want)
	}
	if got := SQLiteSnapshotObjectKey(app, archive, ""); got != SQLiteObjectKey(app, archive) {
		t.Fatalf("empty snapshot object key = %q", got)
	}
	if got := SQLiteSnapshotCompressedObjectKey(app, archive, "", ""); got != SQLiteCompressedObjectKey(app, archive) {
		t.Fatalf("empty snapshot compressed key = %q", got)
	}
	if got := SQLiteSnapshotBundleManifestKey(app, archive, ""); got != SQLiteBundleManifestKey(app, archive) {
		t.Fatalf("empty snapshot manifest key = %q", got)
	}
	if got := SQLiteSnapshotBundlePartKey(app, archive, "", "", 7); got != SQLiteBundlePartKey(app, archive, 7) {
		t.Fatalf("empty snapshot part key = %q", got)
	}
	if got := SQLiteSnapshotObjectKey(app, archive, "not-a-digest"); got != "" {
		t.Fatalf("invalid snapshot object key = %q", got)
	}
	if got := SQLiteSnapshotCompressedObjectKey(app, archive, snapshot, "not-a-digest"); got != "" {
		t.Fatalf("invalid compressed object key = %q", got)
	}
	if got := SQLiteSnapshotBundlePartKey(app, archive, snapshot, "not-a-digest", 7); got != "" {
		t.Fatalf("invalid snapshot part key = %q", got)
	}
	if got := SQLiteSnapshotBundleManifestKey(app, archive, strings.ToUpper(snapshot)); got != "" {
		t.Fatalf("non-canonical snapshot manifest key = %q", got)
	}
}

type sqliteBundleWireObject struct {
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type sqliteBundleWireCompression struct {
	Algorithm string `json:"algorithm"`
}

type sqliteBundleWirePart struct {
	Index  int    `json:"index"`
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type sqliteBundleWireManifest struct {
	Format           string                      `json:"format"`
	App              string                      `json:"app"`
	Archive          string                      `json:"archive"`
	SnapshotID       string                      `json:"snapshot_id,omitempty"`
	GeneratedAt      string                      `json:"generated_at,omitempty"`
	ContentType      string                      `json:"content_type,omitempty"`
	Compression      sqliteBundleWireCompression `json:"compression"`
	Privacy          map[string]any              `json:"privacy,omitempty"`
	Object           sqliteBundleWireObject      `json:"object"`
	CompressedObject sqliteBundleWireObject      `json:"compressed_object"`
	Reconstruct      string                      `json:"reconstruct,omitempty"`
	Counts           map[string]int64            `json:"counts,omitempty"`
	Parts            []sqliteBundleWirePart      `json:"parts"`
}

func decodeStrictSQLiteBundleManifest(body io.Reader) (sqliteBundleWireManifest, error) {
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	var manifest sqliteBundleWireManifest
	if err := decoder.Decode(&manifest); err != nil {
		return sqliteBundleWireManifest{}, fmt.Errorf("decode strict sqlite bundle manifest: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return sqliteBundleWireManifest{}, fmt.Errorf("sqlite bundle manifest has trailing JSON: %v", err)
	}
	return manifest, nil
}

func testSQLiteBundleManifest(app, archive, snapshotID string, sizes ...int64) SQLiteBundleManifest {
	objectSHA := strings.Repeat("a", 64)
	if snapshotID != "" {
		objectSHA = snapshotID
	}
	compressedSHA := strings.Repeat("b", 64)
	parts := make([]SQLiteBundlePart, len(sizes))
	var total int64
	for index, size := range sizes {
		partSHA := strings.Repeat("d", 64)
		parts[index] = SQLiteBundlePart{
			Index:  index,
			Key:    SQLiteSnapshotBundlePartKey(app, archive, snapshotID, partSHA, index),
			Size:   size,
			SHA256: partSHA,
		}
		total += size
	}
	reconstruct := "concatenate parts in index order to current.db.gz, then gzip-decompress to current.db"
	generatedAt := "2026-07-12T12:00:00Z"
	if snapshotID != "" {
		reconstruct = "concatenate parts in index order to archive.db.gz, then gzip-decompress to archive.db"
		generatedAt = ""
	}
	return SQLiteBundleManifest{
		Format:      SQLiteGzipChunkedBundleFormat,
		App:         app,
		Archive:     archive,
		SnapshotID:  snapshotID,
		GeneratedAt: generatedAt,
		ContentType: "application/vnd.sqlite3",
		Compression: SQLiteBundleCompression{
			Algorithm: SQLiteGzipCompression,
		},
		Privacy: map[string]any{
			"policy":   "public-only",
			"scrubbed": true,
		},
		Object: SQLiteBundleObject{
			Key:    SQLiteSnapshotObjectKey(app, archive, snapshotID),
			Size:   1,
			SHA256: objectSHA,
		},
		CompressedObject: SQLiteBundleObject{
			Key:    SQLiteSnapshotCompressedObjectKey(app, archive, snapshotID, compressedSHA),
			Size:   total,
			SHA256: compressedSHA,
		},
		Reconstruct: reconstruct,
		Counts:      map[string]int64{"rows": 1},
		Parts:       parts,
	}
}

func TestSQLiteBundleManifestMatchesNegotiatedWireSchema(t *testing.T) {
	snapshotID := strings.Repeat("c", 64)
	manifest := testSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		snapshotID,
		DefaultSQLiteBundleChunkSize,
	)
	_, body, err := prepareSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		manifest,
	)
	if err != nil {
		t.Fatalf("prepare manifest: %v", err)
	}
	wireManifest, err := decodeStrictSQLiteBundleManifest(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if wireManifest.SnapshotID != snapshotID ||
		wireManifest.ContentType != "application/vnd.sqlite3" ||
		wireManifest.Reconstruct == "" ||
		wireManifest.Privacy["scrubbed"] != true ||
		wireManifest.Counts["rows"] != 1 ||
		len(wireManifest.Parts) != 1 ||
		wireManifest.Parts[0].Size != DefaultSQLiteBundleChunkSize {
		t.Fatalf("wire manifest = %#v", wireManifest)
	}
}

func TestClientUploadSQLiteBundleFilesPreservesAddressingMode(t *testing.T) {
	for _, tc := range []struct {
		name           string
		snapshotScoped bool
	}{
		{name: "legacy"},
		{name: "snapshot", snapshotScoped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := "gitcrawl"
			archive := "gitcrawl/openclaw__openclaw"
			objectContent := []byte("SQLite format 3\x00test payload")
			partContent := []byte("compressed")
			snapshotID := ""
			if tc.snapshotScoped {
				partContent = gzipTestPayload(t, objectContent)
				objectDigest := sha256.Sum256(objectContent)
				snapshotID = fmt.Sprintf("%x", objectDigest)
			}
			manifest := testSQLiteBundleManifest(
				app,
				archive,
				snapshotID,
				int64(len(partContent)),
			)
			if tc.snapshotScoped {
				manifest.Object = SQLiteBundleObject{
					Key:    SQLiteSnapshotObjectKey(app, archive, snapshotID),
					Size:   int64(len(objectContent)),
					SHA256: snapshotID,
				}
			}
			expectedPartSHA := setTestSQLiteBundlePartContent(
				&manifest,
				0,
				partContent,
			)
			part := manifest.Parts[0]
			expectedManifestKey := SQLiteBundleManifestKey(app, archive)
			if tc.snapshotScoped {
				expectedManifestKey = SQLiteSnapshotBundleManifestKey(app, archive, snapshotID)
			}
			dir := t.TempDir()
			partPath := filepath.Join(dir, "part")
			if err := os.WriteFile(partPath, partContent, 0o600); err != nil {
				t.Fatalf("write part: %v", err)
			}
			var uploads []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uploads = append(uploads, r.Header.Get("x-crawl-sqlite-upload"))
				switch r.Header.Get("x-crawl-sqlite-upload") {
				case "bundle-part":
					if r.Header.Get("x-crawl-bundle-part-index") != "0" ||
						r.Header.Get("content-type") != "application/gzip" ||
						r.ContentLength != int64(len(partContent)) ||
						r.Header.Get("x-crawl-content-sha256") != expectedPartSHA ||
						r.Header.Get("x-crawl-compression") != SQLiteGzipCompression ||
						r.Header.Get("x-crawl-snapshot-id") != snapshotID {
						t.Errorf(
							"part headers index=%q content-type=%q length=%d sha=%q compression=%q snapshot=%q",
							r.Header.Get("x-crawl-bundle-part-index"),
							r.Header.Get("content-type"),
							r.ContentLength,
							r.Header.Get("x-crawl-content-sha256"),
							r.Header.Get("x-crawl-compression"),
							r.Header.Get("x-crawl-snapshot-id"),
						)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Errorf("read part body: %v", err)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					if !bytes.Equal(body, partContent) {
						t.Errorf("part body differs")
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
				case "bundle-manifest":
					if got := r.Header.Get("x-crawl-snapshot-id"); got != snapshotID {
						t.Errorf("manifest snapshot header = %q, want %q", got, snapshotID)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Errorf("read manifest: %v", err)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					wireManifest, err := decodeStrictSQLiteBundleManifest(bytes.NewReader(body))
					if err != nil {
						t.Error(err)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					if wireManifest.Format != SQLiteGzipChunkedBundleFormat ||
						wireManifest.SnapshotID != snapshotID ||
						wireManifest.ContentType != "application/vnd.sqlite3" ||
						wireManifest.Reconstruct == "" ||
						wireManifest.Privacy["policy"] != "public-only" ||
						wireManifest.Counts["rows"] != 1 {
						t.Errorf("wire manifest = %#v", wireManifest)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					var manifest SQLiteBundleManifest
					if err := json.Unmarshal(body, &manifest); err != nil {
						t.Errorf("decode response manifest: %v", err)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(SQLiteBundleUploadResult{
						App:      "gitcrawl",
						Archive:  "gitcrawl/openclaw__openclaw",
						Complete: true,
						Bundle: &SQLiteBundle{
							Key:      expectedManifestKey,
							Manifest: &manifest,
						},
					})
				default:
					t.Errorf("unexpected upload kind %q", r.Header.Get("x-crawl-sqlite-upload"))
					http.Error(w, "invalid test request", http.StatusBadRequest)
					return
				}
			}))
			defer server.Close()
			client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret"), UserAgent: "test-agent"})
			result, err := client.UploadSQLiteBundleFiles(context.Background(), app, archive, manifest, []SQLiteBundlePartFile{{
				SQLiteBundlePart: part,
				Path:             partPath,
			}})
			if err != nil {
				t.Fatalf("upload bundle files: %v", err)
			}
			if len(uploads) != 2 || uploads[0] != "bundle-part" || uploads[1] != "bundle-manifest" {
				t.Fatalf("uploads = %#v", uploads)
			}
			if result.Bundle == nil || result.Bundle.Key != expectedManifestKey {
				t.Fatalf("result = %#v", result)
			}
			if err := os.Rename(partPath, partPath+".closed"); err != nil {
				t.Fatalf("part file remained open after upload: %v", err)
			}
		})
	}
}

func TestClientPreservesLegacyMutableBundleFiles(t *testing.T) {
	content := []byte("compressed")
	digest := sha256.Sum256(content)
	for _, tt := range []struct {
		name   string
		size   int64
		sha256 string
	}{
		{name: "known-length-with-digest", size: int64(len(content)), sha256: fmt.Sprintf("%x", digest)},
		{name: "unknown-length-with-digest", size: -1, sha256: fmt.Sprintf("%x", digest)},
		{name: "known-length-without-digest", size: int64(len(content))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			part := SQLiteBundlePartFile{
				SQLiteBundlePart: SQLiteBundlePart{
					Index:  3,
					Key:    "legacy-part",
					Size:   tt.size,
					SHA256: tt.sha256,
				},
				Path: filepath.Join(t.TempDir(), "part"),
			}
			if err := os.WriteFile(part.Path, content, 0o600); err != nil {
				t.Fatalf("write part: %v", err)
			}
			var uploads []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uploads = append(uploads, r.Header.Get("x-crawl-sqlite-upload"))
				switch r.Header.Get("x-crawl-sqlite-upload") {
				case "bundle-part":
					if got := r.Header.Get("x-crawl-bundle-part-index"); got != "3" {
						t.Errorf("part index = %q", got)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					if r.ContentLength != tt.size {
						t.Errorf("content length = %d, want %d", r.ContentLength, tt.size)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					if got := r.Header.Get("x-crawl-content-sha256"); got != tt.sha256 {
						t.Errorf("sha256 header = %q, want %q", got, tt.sha256)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					if tt.size < 0 && !slices.Contains(r.TransferEncoding, "chunked") {
						t.Errorf("transfer encoding = %#v", r.TransferEncoding)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Errorf("read part: %v", err)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					if !bytes.Equal(body, content) {
						t.Errorf("part body = %q", body)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
				case "bundle-manifest":
					var manifest SQLiteBundleManifest
					if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
						t.Errorf("decode manifest: %v", err)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					if manifest.App != "gitcrawl" ||
						manifest.Archive != "gitcrawl/openclaw__openclaw" ||
						manifest.Format != "" ||
						len(manifest.Parts) != 0 {
						t.Errorf("minimal mutable manifest = %#v", manifest)
						http.Error(w, "invalid test request", http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(SQLiteBundleUploadResult{Complete: true})
				default:
					t.Errorf("unexpected upload kind %q", r.Header.Get("x-crawl-sqlite-upload"))
					http.Error(w, "invalid test request", http.StatusBadRequest)
					return
				}
			}))
			defer server.Close()
			client := newTestClient(t, Options{
				Endpoint:      server.URL,
				TokenProvider: StaticToken("secret"),
			})
			if _, err := client.UploadSQLiteBundleFiles(
				context.Background(),
				"gitcrawl",
				"gitcrawl/openclaw__openclaw",
				SQLiteBundleManifest{},
				[]SQLiteBundlePartFile{part},
			); err != nil {
				t.Fatalf("upload legacy mutable bundle: %v", err)
			}
			if !slices.Equal(uploads, []string{"bundle-part", "bundle-manifest"}) {
				t.Fatalf("uploads = %#v", uploads)
			}
		})
	}
}

func gzipTestPayload(t *testing.T, payload []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write(payload); err != nil {
		t.Fatalf("gzip payload: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close gzip payload: %v", err)
	}
	return out.Bytes()
}

func testSnapshotSQLiteBundleFiles(
	t *testing.T,
	objectContent []byte,
	compressedContent []byte,
) (SQLiteBundleManifest, []SQLiteBundlePartFile) {
	t.Helper()
	app := "gitcrawl"
	archive := "gitcrawl/openclaw__openclaw"
	objectDigest := sha256.Sum256(objectContent)
	snapshotID := fmt.Sprintf("%x", objectDigest)
	manifest := testSQLiteBundleManifest(
		app,
		archive,
		snapshotID,
		int64(len(compressedContent)),
	)
	manifest.Object = SQLiteBundleObject{
		Key:    SQLiteSnapshotObjectKey(app, archive, snapshotID),
		Size:   int64(len(objectContent)),
		SHA256: snapshotID,
	}
	setTestSQLiteBundlePartContent(&manifest, 0, compressedContent)
	partPath := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(partPath, compressedContent, 0o600); err != nil {
		t.Fatalf("write snapshot part: %v", err)
	}
	return manifest, []SQLiteBundlePartFile{{
		SQLiteBundlePart: manifest.Parts[0],
		Path:             partPath,
	}}
}

func setTestSQLiteBundleSnapshotID(
	manifest *SQLiteBundleManifest,
	parts []SQLiteBundlePartFile,
	snapshotID string,
) {
	manifest.SnapshotID = snapshotID
	manifest.Object.SHA256 = snapshotID
	manifest.Object.Key = SQLiteSnapshotObjectKey(manifest.App, manifest.Archive, snapshotID)
	manifest.CompressedObject.Key = SQLiteSnapshotCompressedObjectKey(
		manifest.App,
		manifest.Archive,
		snapshotID,
		manifest.CompressedObject.SHA256,
	)
	for index := range manifest.Parts {
		manifest.Parts[index].Key = SQLiteSnapshotBundlePartKey(
			manifest.App,
			manifest.Archive,
			snapshotID,
			manifest.Parts[index].SHA256,
			index,
		)
		parts[index].SQLiteBundlePart = manifest.Parts[index]
	}
}

func TestClientRejectsInvalidSnapshotBundleAggregatesBeforeRequest(t *testing.T) {
	objectContent := []byte("SQLite format 3\x00test payload")
	validCompressed := gzipTestPayload(t, objectContent)

	for _, tc := range []struct {
		name              string
		compressedContent []byte
		mutate            func(*SQLiteBundleManifest, []SQLiteBundlePartFile)
		wantErr           string
	}{
		{
			name:              "compressed-sha256",
			compressedContent: validCompressed,
			mutate: func(manifest *SQLiteBundleManifest, _ []SQLiteBundlePartFile) {
				manifest.CompressedObject.SHA256 = strings.Repeat("0", 64)
				manifest.CompressedObject.Key = SQLiteSnapshotCompressedObjectKey(
					manifest.App,
					manifest.Archive,
					manifest.SnapshotID,
					manifest.CompressedObject.SHA256,
				)
			},
			wantErr: "compressed object does not match",
		},
		{
			name:              "decompressed-sqlite-sha256",
			compressedContent: validCompressed,
			mutate: func(manifest *SQLiteBundleManifest, parts []SQLiteBundlePartFile) {
				setTestSQLiteBundleSnapshotID(manifest, parts, strings.Repeat("0", 64))
			},
			wantErr: "decompressed object does not match",
		},
		{
			name:              "malformed-gzip",
			compressedContent: []byte("not a gzip stream"),
			mutate:            func(*SQLiteBundleManifest, []SQLiteBundlePartFile) {},
			wantErr:           "decompress sqlite bundle snapshot",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest, parts := testSnapshotSQLiteBundleFiles(
				t,
				objectContent,
				tc.compressedContent,
			)
			tc.mutate(&manifest, parts)
			var requests int
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requests++
			}))
			defer server.Close()
			client := newTestClient(t, Options{
				Endpoint:      server.URL,
				TokenProvider: StaticToken("secret"),
			})
			_, err := client.UploadSQLiteBundleFiles(
				context.Background(),
				manifest.App,
				manifest.Archive,
				manifest,
				parts,
			)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("upload error = %v, want %q", err, tc.wantErr)
			}
			if requests != 0 {
				t.Fatalf("requests = %d", requests)
			}
			for _, part := range parts {
				if err := os.Rename(part.Path, part.Path+".closed"); err != nil {
					t.Fatalf("part file remained open after failed preflight: %v", err)
				}
			}
		})
	}
}

func TestClientUploadsImmutablePartSnapshotAfterSameInodeMutation(t *testing.T) {
	objectContent := []byte("SQLite format 3\x00test payload")
	original := gzipTestPayload(t, objectContent)
	changed := append([]byte(nil), original...)
	changed[len(changed)/2] ^= 0xff
	manifest, parts := testSnapshotSQLiteBundleFiles(t, objectContent, original)
	partPath := parts[0].Path
	infoBefore, err := os.Stat(partPath)
	if err != nil {
		t.Fatalf("stat part: %v", err)
	}

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("x-crawl-sqlite-upload") == "bundle-part" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read part: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if !bytes.Equal(body, original) {
				t.Errorf("uploaded part = %q, want immutable %q", body, original)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
			return
		}
		_ = json.NewEncoder(w).Encode(SQLiteBundleUploadResult{Complete: true})
	}))
	defer server.Close()
	mutated := false
	provider := tokenProviderFunc(func(context.Context) (string, error) {
		if !mutated {
			mutated = true
			if err := os.WriteFile(partPath, changed, 0o600); err != nil {
				return "", fmt.Errorf("mutate part: %w", err)
			}
			infoAfter, err := os.Stat(partPath)
			if err != nil {
				return "", fmt.Errorf("restat part: %w", err)
			}
			if !os.SameFile(infoBefore, infoAfter) {
				return "", fmt.Errorf("part mutation replaced the inode")
			}
		}
		return "secret", nil
	})
	client := newTestClient(t, Options{
		Endpoint:      server.URL,
		TokenProvider: provider,
	})
	if _, err := client.UploadSQLiteBundleFiles(
		context.Background(),
		manifest.App,
		manifest.Archive,
		manifest,
		parts,
	); err != nil {
		t.Fatalf("upload bundle: %v", err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d", requests)
	}
	body, err := os.ReadFile(partPath)
	if err != nil {
		t.Fatalf("read mutated source: %v", err)
	}
	if !bytes.Equal(body, changed) {
		t.Fatalf("source part = %q, want mutation %q", body, changed)
	}
}

func TestClientUploadsMutableBundleWithoutTemporaryStaging(t *testing.T) {
	content := []byte("compressed")
	partPath := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(partPath, content, 0o600); err != nil {
		t.Fatalf("write part: %v", err)
	}
	manifest := testSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		"",
		int64(len(content)),
	)
	setTestSQLiteBundlePartContent(&manifest, 0, content)
	parts := []SQLiteBundlePartFile{{
		SQLiteBundlePart: manifest.Parts[0],
		Path:             partPath,
	}}

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("x-crawl-sqlite-upload") == "bundle-part" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read part: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if !bytes.Equal(body, content) {
				t.Errorf("part body = %q", body)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
			return
		}
		_ = json.NewEncoder(w).Encode(SQLiteBundleUploadResult{Complete: true})
	}))
	defer server.Close()

	tempBlocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(tempBlocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write temp blocker: %v", err)
	}
	t.Setenv("TMPDIR", tempBlocker)
	t.Setenv("TMP", tempBlocker)
	t.Setenv("TEMP", tempBlocker)

	client := newTestClient(t, Options{
		Endpoint:      server.URL,
		TokenProvider: StaticToken("secret"),
	})
	if _, err := client.UploadSQLiteBundleFiles(
		context.Background(),
		manifest.App,
		manifest.Archive,
		manifest,
		parts,
	); err != nil {
		t.Fatalf("upload mutable bundle: %v", err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestClientMatchesMutablePartFilesByDeclaredIndex(t *testing.T) {
	contents := [][]byte{[]byte("first-part"), []byte("second-part")}
	manifest := testSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		"",
		int64(len(contents[0])),
		int64(len(contents[1])),
	)
	parts := make([]SQLiteBundlePartFile, len(contents))
	for index, content := range contents {
		setTestSQLiteBundlePartContent(&manifest, index, content)
		path := filepath.Join(t.TempDir(), fmt.Sprintf("part-%d", index))
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatalf("write part %d: %v", index, err)
		}
		parts[index] = SQLiteBundlePartFile{
			SQLiteBundlePart: manifest.Parts[index],
			Path:             path,
		}
	}
	parts[0], parts[1] = parts[1], parts[0]

	var uploaded []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("x-crawl-sqlite-upload") {
		case "bundle-part":
			index, err := strconv.Atoi(r.Header.Get("x-crawl-bundle-part-index"))
			if err != nil {
				t.Errorf("parse part index: %v", err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read part %d: %v", index, err)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			if !bytes.Equal(body, contents[index]) {
				t.Errorf("part %d body = %q", index, body)
				http.Error(w, "invalid test request", http.StatusBadRequest)
				return
			}
			uploaded = append(uploaded, index)
			_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
		case "bundle-manifest":
			_ = json.NewEncoder(w).Encode(SQLiteBundleUploadResult{Complete: true})
		default:
			t.Errorf("unexpected upload kind %q", r.Header.Get("x-crawl-sqlite-upload"))
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
	}))
	defer server.Close()
	client := newTestClient(t, Options{
		Endpoint:      server.URL,
		TokenProvider: StaticToken("secret"),
	})
	if _, err := client.UploadSQLiteBundleFiles(
		context.Background(),
		manifest.App,
		manifest.Archive,
		manifest,
		parts,
	); err != nil {
		t.Fatalf("upload reordered mutable bundle: %v", err)
	}
	if !slices.Equal(uploaded, []int{1, 0}) {
		t.Fatalf("uploaded indexes = %#v", uploaded)
	}
}

func TestClientRejectsDuplicateMutablePartIndexesBeforeRequest(t *testing.T) {
	content := []byte("compressed")
	manifest := testSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		"",
		int64(len(content)),
		int64(len(content)),
	)
	setTestSQLiteBundlePartContent(&manifest, 0, content)
	setTestSQLiteBundlePartContent(&manifest, 1, content)
	paths := []string{
		filepath.Join(t.TempDir(), "part-0"),
		filepath.Join(t.TempDir(), "part-1"),
	}
	for _, path := range paths {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatalf("write part: %v", err)
		}
	}
	baseParts := []SQLiteBundlePartFile{
		{SQLiteBundlePart: manifest.Parts[0], Path: paths[0]},
		{SQLiteBundlePart: manifest.Parts[1], Path: paths[1]},
	}

	for _, tc := range []struct {
		name     string
		manifest SQLiteBundleManifest
		parts    []SQLiteBundlePartFile
		wantErr  string
	}{
		{
			name: "manifest",
			manifest: func() SQLiteBundleManifest {
				value := manifest
				value.Parts = append([]SQLiteBundlePart(nil), manifest.Parts...)
				value.Parts[1].Index = value.Parts[0].Index
				return value
			}(),
			parts:   baseParts,
			wantErr: "manifest repeats part index 0",
		},
		{
			name:     "files",
			manifest: manifest,
			parts: []SQLiteBundlePartFile{
				baseParts[0],
				{SQLiteBundlePart: manifest.Parts[0], Path: paths[1]},
			},
			wantErr: "part files repeat index 0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests int
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requests++
			}))
			defer server.Close()
			client := newTestClient(t, Options{
				Endpoint:      server.URL,
				TokenProvider: StaticToken("secret"),
			})
			_, err := client.UploadSQLiteBundleFiles(
				context.Background(),
				manifest.App,
				manifest.Archive,
				tc.manifest,
				tc.parts,
			)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("upload error = %v, want %q", err, tc.wantErr)
			}
			if requests != 0 {
				t.Fatalf("requests = %d", requests)
			}
		})
	}
}

func TestClientRejectsMutablePartChangedDuringUploadBeforeManifest(t *testing.T) {
	original := []byte("compressed")
	changed := []byte("corrupted!")
	partPath := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(partPath, original, 0o600); err != nil {
		t.Fatalf("write part: %v", err)
	}
	infoBefore, err := os.Stat(partPath)
	if err != nil {
		t.Fatalf("stat part: %v", err)
	}
	manifest := testSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		"",
		int64(len(original)),
	)
	setTestSQLiteBundlePartContent(&manifest, 0, original)
	parts := []SQLiteBundlePartFile{{
		SQLiteBundlePart: manifest.Parts[0],
		Path:             partPath,
	}}

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if got := r.Header.Get("x-crawl-sqlite-upload"); got != "bundle-part" {
			t.Errorf("unexpected upload kind %q", got)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read part: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
	}))
	defer server.Close()
	mutated := false
	provider := tokenProviderFunc(func(context.Context) (string, error) {
		if !mutated {
			mutated = true
			if err := os.WriteFile(partPath, changed, 0o600); err != nil {
				return "", fmt.Errorf("mutate part: %w", err)
			}
			infoAfter, err := os.Stat(partPath)
			if err != nil {
				return "", fmt.Errorf("restat part: %w", err)
			}
			if !os.SameFile(infoBefore, infoAfter) {
				return "", fmt.Errorf("part mutation replaced the inode")
			}
		}
		return "secret", nil
	})
	client := newTestClient(t, Options{
		Endpoint:      server.URL,
		TokenProvider: provider,
	})
	_, err = client.UploadSQLiteBundleFiles(
		context.Background(),
		manifest.App,
		manifest.Archive,
		manifest,
		parts,
	)
	if err == nil || !strings.Contains(err.Error(), "changed during upload") {
		t.Fatalf("upload error = %v", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want part only", requests)
	}
}

func TestClientBoundsMutablePartGrowthDuringUpload(t *testing.T) {
	content := []byte("compressed")
	partPath := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(partPath, content, 0o600); err != nil {
		t.Fatalf("write part: %v", err)
	}
	manifest := testSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		"",
		int64(len(content)),
	)
	setTestSQLiteBundlePartContent(&manifest, 0, content)
	parts := []SQLiteBundlePartFile{{
		SQLiteBundlePart: manifest.Parts[0],
		Path:             partPath,
	}}

	var requests int
	httpClient := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if got := r.Header.Get("x-crawl-sqlite-upload"); got != "bundle-part" {
			t.Fatalf("unexpected upload kind %q", got)
		}
		body := make([]byte, len(content))
		if _, err := io.ReadFull(r.Body, body); err != nil {
			t.Fatalf("read declared part body: %v", err)
		}
		if !bytes.Equal(body, content) {
			t.Fatalf("part body = %q", body)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"complete":true}`)),
			Request:    r,
		}, nil
	})}
	appended := false
	client, err := NewClient(Options{
		Endpoint:   "https://remote.test",
		HTTPClient: httpClient,
		TokenProvider: tokenProviderFunc(func(context.Context) (string, error) {
			if !appended {
				appended = true
				file, err := os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					return "", err
				}
				_, writeErr := file.Write(bytes.Repeat([]byte("tail"), 1024*1024))
				closeErr := file.Close()
				if writeErr != nil {
					return "", writeErr
				}
				if closeErr != nil {
					return "", closeErr
				}
			}
			return "secret", nil
		}),
	})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	_, err = client.UploadSQLiteBundleFiles(
		context.Background(),
		manifest.App,
		manifest.Archive,
		manifest,
		parts,
	)
	if err == nil || !strings.Contains(err.Error(), "changed during upload") {
		t.Fatalf("upload error = %v", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want part only", requests)
	}
}

func TestClientKeepsUnknownLengthGrowthProbeOutOfMutableBundleUpload(t *testing.T) {
	content := []byte("compressed")
	partPath := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(partPath, content, 0o600); err != nil {
		t.Fatalf("write part: %v", err)
	}
	part := SQLiteBundlePartFile{
		SQLiteBundlePart: SQLiteBundlePart{
			Index: 0,
			Size:  -1,
		},
		Path: partPath,
	}

	var requests int
	var uploaded []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if got := r.Header.Get("x-crawl-sqlite-upload"); got != "bundle-part" {
			t.Errorf("unexpected upload kind %q", got)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if r.ContentLength != -1 {
			t.Errorf("content length = %d, want unknown", r.ContentLength)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if !slices.Contains(r.TransferEncoding, "chunked") {
			t.Errorf("transfer encoding = %#v", r.TransferEncoding)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		var err error
		uploaded, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read part: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
	}))
	defer server.Close()

	appended := false
	client, err := NewClient(Options{
		Endpoint: server.URL,
		TokenProvider: tokenProviderFunc(func(context.Context) (string, error) {
			if !appended {
				appended = true
				file, err := os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					return "", err
				}
				_, writeErr := file.Write(bytes.Repeat([]byte("tail"), 1024*1024))
				closeErr := file.Close()
				if writeErr != nil {
					return "", writeErr
				}
				if closeErr != nil {
					return "", closeErr
				}
			}
			return "secret", nil
		}),
	})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	_, err = client.UploadSQLiteBundleFiles(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		SQLiteBundleManifest{},
		[]SQLiteBundlePartFile{part},
	)
	if err == nil || !strings.Contains(err.Error(), "changed during upload") {
		t.Fatalf("upload error = %v", err)
	}
	if !bytes.Equal(uploaded, content) {
		t.Fatalf("uploaded part = %q, want original content only", uploaded)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want part only", requests)
	}
}

func setTestSQLiteBundlePartContent(manifest *SQLiteBundleManifest, index int, content []byte) string {
	sum := sha256.Sum256(content)
	value := fmt.Sprintf("%x", sum)
	part := &manifest.Parts[index]
	part.SHA256 = value
	part.Key = SQLiteSnapshotBundlePartKey(
		manifest.App,
		manifest.Archive,
		manifest.SnapshotID,
		value,
		index,
	)
	if len(manifest.Parts) == 1 {
		manifest.CompressedObject.SHA256 = value
		manifest.CompressedObject.Key = SQLiteSnapshotCompressedObjectKey(
			manifest.App,
			manifest.Archive,
			manifest.SnapshotID,
			value,
		)
	}
	return value
}

func TestClientRejectsChangedSQLiteBundlePartContentBeforeRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, path string, content []byte)
	}{
		{
			name: "same-size-mutation",
			mutate: func(t *testing.T, path string, content []byte) {
				t.Helper()
				if err := os.WriteFile(path, content, 0o600); err != nil {
					t.Fatalf("mutate part: %v", err)
				}
			},
		},
		{
			name: "same-size-replacement",
			mutate: func(t *testing.T, path string, content []byte) {
				t.Helper()
				replacement := path + ".replacement"
				if err := os.WriteFile(replacement, content, 0o600); err != nil {
					t.Fatalf("write replacement: %v", err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove original part: %v", err)
				}
				if err := os.Rename(replacement, path); err != nil {
					t.Fatalf("replace part: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := []byte("compressed")
			changed := []byte("corrupted!")
			if len(changed) != len(original) {
				t.Fatal("same-size fixture mismatch")
			}
			partPath := filepath.Join(t.TempDir(), "part")
			if err := os.WriteFile(partPath, original, 0o600); err != nil {
				t.Fatalf("write part: %v", err)
			}
			manifest := testSQLiteBundleManifest(
				"gitcrawl",
				"gitcrawl/openclaw__openclaw",
				"",
				int64(len(original)),
			)
			setTestSQLiteBundlePartContent(&manifest, 0, original)
			part := manifest.Parts[0]
			tc.mutate(t, partPath, changed)

			var requests int
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requests++
			}))
			defer server.Close()
			client := newTestClient(t, Options{
				Endpoint:      server.URL,
				TokenProvider: StaticToken("secret"),
			})
			_, err := client.UploadSQLiteBundleFiles(
				context.Background(),
				manifest.App,
				manifest.Archive,
				manifest,
				[]SQLiteBundlePartFile{{
					SQLiteBundlePart: part,
					Path:             partPath,
				}},
			)
			if err == nil || !strings.Contains(err.Error(), "sha256 does not match") {
				t.Fatalf("upload error = %v", err)
			}
			if requests != 0 {
				t.Fatalf("requests = %d", requests)
			}
			if err := os.Rename(partPath, partPath+".closed"); err != nil {
				t.Fatalf("part file remained open after failed preflight: %v", err)
			}
		})
	}
}

func TestCopyValidatedSQLiteBundlePartBoundsGrowingFileReads(t *testing.T) {
	content := bytes.Repeat([]byte("compressed"), 1024)
	path := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write part: %v", err)
	}
	digest := sha256.Sum256(content)
	part := SQLiteBundlePartFile{
		SQLiteBundlePart: SQLiteBundlePart{
			Index:  0,
			Size:   int64(len(content)),
			SHA256: fmt.Sprintf("%x", digest),
		},
		Path: path,
	}
	writer := &appendOnWrite{
		dst:  io.Discard,
		path: path,
		tail: bytes.Repeat([]byte("appended-tail"), 256*1024),
	}
	err := copyValidatedSQLiteBundlePart(
		context.Background(),
		0,
		part,
		writer,
	)
	if err == nil || !strings.Contains(err.Error(), "changed during validation") {
		t.Fatalf("validation error = %v", err)
	}
	if writer.written != int64(len(content))+1 {
		t.Fatalf("part bytes read = %d, want declared size plus one", writer.written)
	}
}

func TestOpenValidatedSnapshotSQLiteBundleFilesRetainsImmutableCopies(t *testing.T) {
	objectContent := []byte("SQLite format 3\x00test payload")
	original := gzipTestPayload(t, objectContent)
	replacement := []byte("corrupted!")
	manifest, partFiles := testSnapshotSQLiteBundleFiles(t, objectContent, original)
	partPath := partFiles[0].Path
	parts, err := openValidatedSnapshotSQLiteBundleFiles(
		context.Background(),
		manifest,
		partFiles,
	)
	if err != nil {
		t.Fatalf("open validated parts: %v", err)
	}
	defer closeValidatedSnapshotSQLiteBundleFiles(parts)

	replacementPath := partPath + ".replacement"
	if err := os.WriteFile(replacementPath, replacement, 0o600); err != nil {
		t.Fatalf("write replacement: %v", err)
	}
	if err := os.Remove(partPath); err != nil {
		t.Fatalf("remove original path: %v", err)
	}
	if err := os.Rename(replacementPath, partPath); err != nil {
		t.Fatalf("replace part path: %v", err)
	}
	body, err := io.ReadAll(parts[0].file)
	if err != nil {
		t.Fatalf("read retained part: %v", err)
	}
	if !bytes.Equal(body, original) {
		t.Fatalf("retained part = %q, want %q", body, original)
	}
}

func TestOpenValidatedSnapshotSQLiteBundleFilesClosesHandlesOnFailure(t *testing.T) {
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "part-0")
	secondPath := filepath.Join(dir, "part-1")
	firstContent := []byte("first-part")
	secondContent := []byte("second-par")
	for path, content := range map[string][]byte{
		firstPath:  firstContent,
		secondPath: secondContent,
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatalf("write %s: %v", filepath.Base(path), err)
		}
	}
	manifest := testSQLiteBundleManifest(
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		strings.Repeat("c", 64),
		int64(len(firstContent)),
		int64(len(secondContent)),
	)
	setTestSQLiteBundlePartContent(&manifest, 0, firstContent)
	setTestSQLiteBundlePartContent(&manifest, 1, []byte("other-data"))
	partFiles := []SQLiteBundlePartFile{
		{SQLiteBundlePart: manifest.Parts[0], Path: firstPath},
		{SQLiteBundlePart: manifest.Parts[1], Path: secondPath},
	}
	before, countable := openFileDescriptorCount()
	for range 32 {
		_, err := openValidatedSnapshotSQLiteBundleFiles(context.Background(), manifest, partFiles)
		if err == nil || !strings.Contains(err.Error(), "sha256 does not match") {
			t.Fatalf("validation error = %v", err)
		}
	}
	if countable {
		after, _ := openFileDescriptorCount()
		if after != before {
			t.Fatalf("open descriptors = %d, want %d", after, before)
		}
	}
	for _, path := range []string{firstPath, secondPath} {
		if err := os.Rename(path, path+".closed"); err != nil {
			t.Fatalf("%s remained open after failed preflight: %v", filepath.Base(path), err)
		}
	}
}

func openFileDescriptorCount() (int, bool) {
	for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
		entries, err := os.ReadDir(dir)
		if err == nil {
			return len(entries), true
		}
	}
	return 0, false
}

func TestSQLiteBundleUploadLimitsMatchRemoteContract(t *testing.T) {
	manifest := func(snapshotScoped bool, sizes ...int64) SQLiteBundleManifest {
		snapshotID := ""
		if snapshotScoped {
			snapshotID = strings.Repeat("a", 64)
		}
		return testSQLiteBundleManifest("gitcrawl", "gitcrawl/openclaw__openclaw", snapshotID, sizes...)
	}
	withObjectSize := func(manifest SQLiteBundleManifest, size int64) SQLiteBundleManifest {
		manifest.Object.Size = size
		return manifest
	}

	for _, tc := range []struct {
		name     string
		manifest SQLiteBundleManifest
		wantErr  string
	}{
		{
			name:     "mutable-default-boundary",
			manifest: manifest(false, DefaultMutableSQLiteBundleChunkSize),
		},
		{
			name:     "legacy-mutable-boundary",
			manifest: manifest(false, DefaultSQLiteBundleChunkSize),
		},
		{
			name:     "snapshot-compatibility-boundary",
			manifest: manifest(true, DefaultSQLiteBundleChunkSize),
		},
		{
			name:     "legacy-mutable-part-over-snapshot-limit",
			manifest: manifest(false, DefaultSQLiteBundleChunkSize+1),
		},
		{
			name:     "snapshot-part-too-large",
			manifest: manifest(true, DefaultSQLiteBundleChunkSize+1),
			wantErr:  "part 0 size",
		},
		{
			name: "legacy-mutable-object-over-snapshot-limit",
			manifest: withObjectSize(
				manifest(false, 1),
				maxSQLiteBundleObjectSize+1,
			),
		},
		{
			name: "snapshot-object-too-large",
			manifest: withObjectSize(
				manifest(true, 1),
				maxSQLiteBundleObjectSize+1,
			),
			wantErr: "object size",
		},
		{
			name:     "legacy-mutable-many-parts",
			manifest: manifest(false, 1, 1, 1, 1, 1, 1, 1, 1, 1),
		},
		{
			name: "legacy-mutable-large-total",
			manifest: manifest(
				false,
				DefaultSQLiteBundleChunkSize,
				DefaultSQLiteBundleChunkSize,
				1,
			),
		},
		{
			name:     "snapshot-too-many-parts",
			manifest: manifest(true, 1, 1, 1, 1, 1, 1, 1, 1, 1),
			wantErr:  "between 1 and 8 parts",
		},
		{
			name:     "snapshot-compressed-total-too-large",
			manifest: manifest(true, DefaultSQLiteBundleChunkSize, DefaultSQLiteBundleChunkSize, 1),
			wantErr:  "compressed size",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSQLiteBundleManifest(
				tc.manifest,
				"gitcrawl",
				"gitcrawl/openclaw__openclaw",
			)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate limits: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate limits err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestSQLiteBundleManifestSizeLimitsMatchAddressingMode(t *testing.T) {
	if got := sqliteBundleManifestSizeLimit(true); got != maxSQLiteSnapshotBundleManifestBytes {
		t.Fatalf("snapshot manifest limit = %d", got)
	}
	if got := sqliteBundleManifestSizeLimit(false); got != maxSQLiteMutableBundleManifestBytes {
		t.Fatalf("mutable manifest limit = %d", got)
	}
	for _, tc := range []struct {
		name           string
		snapshotScoped bool
		limit          int64
	}{
		{
			name:           "snapshot",
			snapshotScoped: true,
			limit:          maxSQLiteSnapshotBundleManifestBytes,
		},
		{
			name:  "mutable",
			limit: maxSQLiteMutableBundleManifestBytes,
		},
	} {
		t.Run(tc.name+"-exact", func(t *testing.T) {
			if err := validateSQLiteBundleManifestSize(tc.limit, tc.snapshotScoped); err != nil {
				t.Fatalf("validate exact limit: %v", err)
			}
		})
		t.Run(tc.name+"-over", func(t *testing.T) {
			if err := validateSQLiteBundleManifestSize(tc.limit+1, tc.snapshotScoped); err == nil {
				t.Fatal("validate over limit succeeded")
			}
		})
	}

	app := "gitcrawl"
	archive := "gitcrawl/openclaw__openclaw"
	mutable := testSQLiteBundleManifest(app, archive, "", 1)
	mutable.Privacy["padding"] = strings.Repeat("x", int(maxSQLiteSnapshotBundleManifestBytes))
	if _, body, err := prepareSQLiteBundleManifest(app, archive, mutable); err != nil {
		t.Fatalf("prepare mutable manifest between limits: %v", err)
	} else if int64(len(body)) <= maxSQLiteSnapshotBundleManifestBytes ||
		int64(len(body)) > maxSQLiteMutableBundleManifestBytes {
		t.Fatalf("mutable manifest size = %d", len(body))
	}

	snapshot := testSQLiteBundleManifest(app, archive, strings.Repeat("a", 64), 1)
	snapshot.Privacy["padding"] = strings.Repeat("x", int(maxSQLiteSnapshotBundleManifestBytes))
	if _, _, err := prepareSQLiteBundleManifest(app, archive, snapshot); err == nil ||
		!strings.Contains(err.Error(), "must not exceed 65536 bytes") {
		t.Fatalf("snapshot manifest error = %v", err)
	}

	mutable.Privacy["padding"] = strings.Repeat("x", int(maxSQLiteMutableBundleManifestBytes))
	if _, _, err := prepareSQLiteBundleManifest(app, archive, mutable); err == nil ||
		!strings.Contains(err.Error(), "must not exceed 1048576 bytes") {
		t.Fatalf("oversized mutable manifest error = %v", err)
	}
}

func TestSQLiteBundleManifestNumberEncoding(t *testing.T) {
	app, archive := "example", "archive"
	for _, literal := range []json.Number{"", "0", "-0", "1.200", "1e+002", "+1", "01", "1.", "NaN"} {
		manifest := testSQLiteBundleManifest(app, archive, "", 1)
		manifest.Privacy["number"] = literal
		want, encodeErr := json.Marshal(literal)
		_, body, err := prepareSQLiteBundleManifest(app, archive, manifest)
		if (err == nil) != (encodeErr == nil) {
			t.Fatalf("literal %q: prepare = %v, json.Marshal = %v", literal, err, encodeErr)
		}
		if err != nil {
			continue
		}
		var wire struct {
			Privacy map[string]json.RawMessage
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatal(err)
		}
		if got := wire.Privacy["number"]; !bytes.Equal(got, want) {
			t.Fatalf("literal %q encoded as %s, want %s", literal, got, want)
		}
	}
}

func TestSQLiteBundleManifestAllowsNestedSlicePrefixes(t *testing.T) {
	app, archive := "example", "archive"
	manifest := testSQLiteBundleManifest(app, archive, "", 1)
	values := []any{"first", nil, nil}
	values[1] = values[:1]
	values[2] = values[:2]
	manifest.Privacy["list"] = values
	_, body, err := prepareSQLiteBundleManifest(app, archive, manifest)
	if err != nil {
		t.Fatal(err)
	}
	var persisted SQLiteBundleManifest
	if err := json.Unmarshal(body, &persisted); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(persisted.Privacy["list"])
	if err != nil || string(got) != `["first",["first"],["first",["first"]]]` {
		t.Fatalf("persisted list = %s, err = %v", got, err)
	}
}

func TestSQLiteBundleManifestUsesPersistedRepresentation(t *testing.T) {
	app := "gitcrawl"
	archive := "gitcrawl/openclaw__openclaw"
	manifest := testSQLiteBundleManifest(app, archive, strings.Repeat("a", 64), 1)
	manifest.Privacy["html"] = "<>&"
	manifest.Privacy["nested"] = map[string]any{
		"list": []any{
			nil,
			true,
			false,
			int64(-2),
			uint64(3),
			1e-9,
			json.Number("1.25"),
			[]byte("bytes"),
		},
	}

	size, err := preflightSQLiteBundleManifestEncoding(
		manifest,
		maxSQLiteSnapshotBundleManifestBytes,
	)
	if err != nil {
		t.Fatalf("preflight manifest: %v", err)
	}
	_, body, err := prepareSQLiteBundleManifest(app, archive, manifest)
	if err != nil {
		t.Fatalf("prepare manifest: %v", err)
	}
	if int64(len(body)) != size {
		t.Fatalf("manifest body size = %d, preflight = %d", len(body), size)
	}
	if bytes.HasSuffix(body, []byte("\n")) {
		t.Fatal("persisted manifest representation has a trailing newline")
	}
	if !bytes.Contains(body, []byte("\n  \"format\":")) ||
		!bytes.Contains(body, []byte(`"html": "<>&"`)) {
		t.Fatalf("manifest body is not crawl-remote persisted JSON:\n%s", body)
	}
}

func TestSQLiteBundleManifestRejectsCompactInputThatExpandsPastPersistedLimit(t *testing.T) {
	app := "gitcrawl"
	archive := "gitcrawl/openclaw__openclaw"
	manifest := testSQLiteBundleManifest(app, archive, strings.Repeat("a", 64), 1)
	manifest.Privacy["padding"] = ""

	compactBase, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal compact base: %v", err)
	}
	var prettyBase bytes.Buffer
	encoder := json.NewEncoder(&prettyBase)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(manifest); err != nil {
		t.Fatalf("encode pretty base: %v", err)
	}
	prettyBytes := bytes.TrimSuffix(prettyBase.Bytes(), []byte("\n"))
	if len(prettyBytes) <= len(compactBase) {
		t.Fatalf("pretty base size = %d, compact = %d", len(prettyBytes), len(compactBase))
	}

	padding := int(maxSQLiteSnapshotBundleManifestBytes) - len(compactBase)
	if padding <= 0 {
		t.Fatalf("base manifest already exceeds snapshot limit: %d", len(compactBase))
	}
	manifest.Privacy["padding"] = strings.Repeat("x", padding)
	compact, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal compact manifest: %v", err)
	}
	var pretty bytes.Buffer
	encoder = json.NewEncoder(&pretty)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(manifest); err != nil {
		t.Fatalf("encode pretty manifest: %v", err)
	}
	prettyBytes = bytes.TrimSuffix(pretty.Bytes(), []byte("\n"))
	if len(compact) != int(maxSQLiteSnapshotBundleManifestBytes) ||
		len(prettyBytes) <= int(maxSQLiteSnapshotBundleManifestBytes) {
		t.Fatalf(
			"fixture sizes compact=%d pretty=%d limit=%d",
			len(compact),
			len(prettyBytes),
			maxSQLiteSnapshotBundleManifestBytes,
		)
	}
	if _, _, err := prepareSQLiteBundleManifest(app, archive, manifest); err == nil ||
		!strings.Contains(err.Error(), "must not exceed 65536 bytes") {
		t.Fatalf("prepare compact-expansion manifest error = %v", err)
	}
}

func TestSQLiteBundleManifestPreflightDoesNotInvokeCustomMarshalers(t *testing.T) {
	app := "gitcrawl"
	archive := "gitcrawl/openclaw__openclaw"
	manifest := testSQLiteBundleManifest(app, archive, "", 1)
	called := false
	manifest.Privacy["payload"] = marshalerProbe{called: &called}

	if _, _, err := prepareSQLiteBundleManifest(app, archive, manifest); err == nil ||
		!strings.Contains(err.Error(), "unsupported type") {
		t.Fatalf("prepare custom marshaler error = %v", err)
	}
	if called {
		t.Fatal("custom marshaler was invoked before the manifest allocation bound")
	}
}

func TestClientAllowsLegacyMutablePartIndexesBeyondSnapshotLimit(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if got := r.Header.Get("x-crawl-bundle-part-index"); got != "8" {
			t.Errorf("part index = %q", got)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
	}))
	defer server.Close()
	client := newTestClient(t, Options{
		Endpoint:      server.URL,
		TokenProvider: StaticToken("secret"),
	})
	if _, err := client.UploadSQLiteBundlePart(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		SQLiteBundlePartUpload{
			Index:       maxSQLiteBundleParts,
			Body:        strings.NewReader("x"),
			Size:        1,
			SHA256:      strings.Repeat("a", 64),
			Compression: SQLiteGzipCompression,
		},
	); err != nil {
		t.Fatalf("upload legacy mutable part: %v", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestClientPreservesUnknownLengthMutablePartTransport(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.ContentLength != -1 {
			t.Errorf("content length = %d, want unknown", r.ContentLength)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if !slices.Contains(r.TransferEncoding, "chunked") {
			t.Errorf("transfer encoding = %#v", r.TransferEncoding)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		if string(body) != "compressed" {
			t.Errorf("body = %q", body)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(SQLiteUploadResult{Complete: true})
	}))
	defer server.Close()
	client := newTestClient(t, Options{
		Endpoint:      server.URL,
		TokenProvider: StaticToken("secret"),
	})
	if _, err := client.UploadSQLiteBundlePart(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		SQLiteBundlePartUpload{
			Body: strings.NewReader("compressed"),
			Size: -1,
		},
	); err != nil {
		t.Fatalf("upload unknown-length mutable part: %v", err)
	}
	if _, err := client.UploadSQLiteBundlePart(
		context.Background(),
		"gitcrawl",
		"gitcrawl/openclaw__openclaw",
		SQLiteBundlePartUpload{
			Body:       strings.NewReader("compressed"),
			Size:       -1,
			SnapshotID: strings.Repeat("a", 64),
		},
	); err == nil || !strings.Contains(err.Error(), "size must be non-negative") {
		t.Fatalf("snapshot unknown-length error = %v", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestClientPreflightsCompleteSQLiteBundleManifestBeforePartUploads(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Errorf("unexpected request")
		http.Error(w, "invalid test request", http.StatusBadRequest)
		return
	}))
	defer server.Close()
	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	partPath := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(partPath, []byte("compressed"), 0o600); err != nil {
		t.Fatalf("write part: %v", err)
	}

	for _, tc := range []struct {
		name       string
		snapshotID string
		mutate     func(*SQLiteBundleManifest)
		wantErr    string
	}{
		{
			name: "invalid-privacy-json",
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Privacy["ratio"] = math.NaN()
			},
			wantErr: "unsupported value",
		},
		{
			name:       "invalid-schema",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Compression.Algorithm = "zstd"
			},
			wantErr: `compression must be "gzip"`,
		},
		{
			name:       "snapshot-manifest-over-64-kib",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Privacy["padding"] = strings.Repeat(
					"x",
					int(maxSQLiteSnapshotBundleManifestBytes),
				)
			},
			wantErr: "must not exceed 65536 bytes",
		},
		{
			name:       "invalid-snapshot-reconstruct",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Reconstruct = "concatenate the parts somehow"
			},
			wantErr: "sqlite bundle reconstruct must be",
		},
		{
			name:       "snapshot-generated-at",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.GeneratedAt = "2026-07-12T15:00:00Z"
			},
			wantErr: "snapshot sqlite bundle generated_at must be omitted",
		},
		{
			name:       "empty-snapshot-privacy-key",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Privacy[""] = true
			},
			wantErr: "sqlite bundle privacy key must not be empty",
		},
		{
			name:       "oversized-snapshot-privacy-key",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Privacy[strings.Repeat("\u00e9", maxSQLiteBundleMetadataBytes/2+1)] = true
			},
			wantErr: "sqlite bundle privacy key must not exceed 1024 UTF-8 bytes",
		},
		{
			name:       "invalid-utf8-snapshot-privacy-key",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Privacy[string([]byte{0xff})] = true
			},
			wantErr: "sqlite bundle privacy key must be valid UTF-8",
		},
		{
			name:       "oversized-snapshot-count-name",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Counts[strings.Repeat("\u00e9", maxSQLiteBundleMetadataBytes/2+1)] = 1
			},
			wantErr: "sqlite bundle count name must not exceed 1024 UTF-8 bytes",
		},
		{
			name:       "unsafe-snapshot-count",
			snapshotID: strings.Repeat("c", 64),
			mutate: func(manifest *SQLiteBundleManifest) {
				manifest.Counts["rows"] = maxSQLiteBundleSafeInteger + 1
			},
			wantErr: `sqlite bundle count "rows" must be a non-negative safe integer`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := testSQLiteBundleManifest(
				"gitcrawl",
				"gitcrawl/openclaw__openclaw",
				tc.snapshotID,
				int64(len("compressed")),
			)
			tc.mutate(&manifest)
			_, err := client.UploadSQLiteBundleFiles(
				context.Background(),
				"gitcrawl",
				"gitcrawl/openclaw__openclaw",
				manifest,
				[]SQLiteBundlePartFile{{
					SQLiteBundlePart: manifest.Parts[0],
					Path:             partPath,
				}},
			)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("upload err = %v, want %q", err, tc.wantErr)
			}
			if requests != 0 {
				t.Fatalf("requests = %d", requests)
			}
		})
	}
}

func TestClientScopesSQLiteBundlePartLimitToSnapshots(t *testing.T) {
	var requests int
	httpClient := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"complete":true}`)),
			Request:    r,
		}, nil
	})}
	client := newTestClient(t, Options{
		Endpoint:      "https://remote.test",
		HTTPClient:    httpClient,
		TokenProvider: StaticToken("secret"),
	})
	if _, err := client.UploadSQLiteBundlePart(context.Background(), "gitcrawl", "archive", SQLiteBundlePartUpload{
		Body: strings.NewReader("x"),
		Size: DefaultSQLiteBundleChunkSize + 1,
	}); err != nil {
		t.Fatalf("legacy mutable part upload: %v", err)
	}
	if _, err := client.UploadSQLiteBundlePart(context.Background(), "gitcrawl", "archive", SQLiteBundlePartUpload{
		Body:       strings.NewReader("x"),
		Size:       DefaultSQLiteBundleChunkSize,
		SnapshotID: strings.Repeat("a", 64),
	}); err != nil {
		t.Fatalf("snapshot part at limit: %v", err)
	}
	if _, err := client.UploadSQLiteBundlePart(context.Background(), "gitcrawl", "archive", SQLiteBundlePartUpload{
		Body:       strings.NewReader("x"),
		Size:       DefaultSQLiteBundleChunkSize + 1,
		SnapshotID: strings.Repeat("a", 64),
	}); err == nil || !strings.Contains(err.Error(), "part 0 size") {
		t.Fatalf("snapshot part upload err = %v", err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2 accepted boundaries", requests)
	}
}

func TestClientRejectsInvalidSQLiteBundleSnapshotIDs(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Errorf("unexpected request")
		http.Error(w, "invalid test request", http.StatusBadRequest)
		return
	}))
	defer server.Close()
	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	invalid := strings.Repeat("g", 64)
	if _, err := client.UploadSQLiteBundlePart(context.Background(), "gitcrawl", "archive", SQLiteBundlePartUpload{
		Body:       strings.NewReader("compressed"),
		Size:       int64(len("compressed")),
		SnapshotID: invalid,
	}); err == nil || !strings.Contains(err.Error(), "lowercase sha256 digest") {
		t.Fatalf("part upload err = %v", err)
	}
	if _, err := client.UploadSQLiteBundleManifest(context.Background(), "gitcrawl", "archive", SQLiteBundleManifest{
		SnapshotID: invalid,
	}); err == nil || !strings.Contains(err.Error(), "lowercase sha256 digest") {
		t.Fatalf("manifest upload err = %v", err)
	}
	if requests != 0 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestClientErrorDecoding(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden","message":"wrong team"}`))
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL, TokenProvider: StaticToken("secret")})
	_, err := client.Whoami(context.Background())
	var remoteErr *Error
	if !errors.As(err, &remoteErr) {
		t.Fatalf("err = %T %v", err, err)
	}
	if remoteErr.Status != http.StatusForbidden || remoteErr.Code != "forbidden" || remoteErr.Message != "wrong team" {
		t.Fatalf("remote err = %#v", remoteErr)
	}
}

func TestClientFromConfigUsesEnvToken(t *testing.T) {
	t.Setenv("CRAWL_REMOTE_FROM_CONFIG", "env-token")
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("authorization")
		_ = json.NewEncoder(w).Encode(Identity{Owner: "owner@example.com", Org: "openclaw"})
	}))
	defer server.Close()

	cfg := Config{Mode: ModeCloud, Endpoint: server.URL, TokenEnv: "CRAWL_REMOTE_FROM_CONFIG"}
	client, err := NewClientFromConfig(cfg, Options{})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	if _, err := client.Whoami(context.Background()); err != nil {
		t.Fatalf("whoami: %v", err)
	}
	if auth != "Bearer env-token" {
		t.Fatalf("auth = %q", auth)
	}
}

func TestBaseContractValidates(t *testing.T) {
	contract := BaseContract()
	if err := contract.Validate(); err != nil {
		t.Fatalf("contract validate: %v", err)
	}
	if contract.ProtocolVersion != ProtocolVersion {
		t.Fatalf("protocol version = %q", contract.ProtocolVersion)
	}
	if !hasRoute(contract, http.MethodGet, ContractPath, AuthPublic) {
		t.Fatalf("contract route missing")
	}
	if !hasRoute(contract, http.MethodPost, "/v1/apps/:app/archives/:archive/cutover", AuthPublisher) {
		t.Fatalf("contract cutover route missing")
	}
	if !hasRoute(contract, http.MethodGet, "/v1/apps/:app/archives/:archive/publish-status", AuthPublisher) {
		t.Fatalf("contract publisher status route missing")
	}
}

func TestClientContractIsPublic(t *testing.T) {
	var sawAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ContractPath {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		sawAuth = r.Header.Get("authorization")
		_ = json.NewEncoder(w).Encode(testServiceContract())
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL})
	contract, err := client.Contract(context.Background())
	if err != nil {
		t.Fatalf("contract: %v", err)
	}
	if sawAuth != "" {
		t.Fatalf("contract should not send authorization header, got %q", sawAuth)
	}
	if err := contract.Validate(); err != nil {
		t.Fatalf("validate response: %v", err)
	}
}

func TestChainTokenProviderSkipsNilAndUsesFirstToken(t *testing.T) {
	t.Setenv("CRAWL_REMOTE_CHAIN_TOKEN", "chain-token")
	provider := ChainTokenProvider{nil, EnvTokenProvider{Name: "CRAWL_REMOTE_CHAIN_TOKEN"}, StaticToken("fallback")}
	token, err := provider.Token(context.Background())
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if token != "chain-token" {
		t.Fatalf("token = %q", token)
	}
}

func TestLoginPollSecretHash(t *testing.T) {
	secret, err := NewLoginPollSecret()
	if err != nil {
		t.Fatalf("new secret: %v", err)
	}
	if secret == "" {
		t.Fatal("secret is empty")
	}
	if got := LoginPollSecretHash(" poll-secret "); got != LoginPollSecretHash("poll-secret") {
		t.Fatalf("hash should trim surrounding spaces")
	}
	if got := LoginPollSecretHash("poll-secret"); got != "0e3e16e9ef6f0c4887962402b8af7242b241128b711567a0baff5902dd3540b8" {
		t.Fatalf("hash = %q", got)
	}
}

func TestLoginWithGitHubToken(t *testing.T) {
	var sawToken string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/auth/github/token" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		var req GitHubTokenLoginRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		sawToken = req.Token
		_ = json.NewEncoder(w).Encode(LoginPollResult{
			Status: "complete",
			Token:  "session-token",
			Org:    "openclaw",
			Login:  "alice",
		})
	}))
	defer server.Close()

	client := newTestClient(t, Options{Endpoint: server.URL})
	result, err := client.LoginWithGitHubToken(context.Background(), " github-token ")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if sawToken != "github-token" {
		t.Fatalf("github token = %q", sawToken)
	}
	if result.Status != "complete" || result.Token != "session-token" || result.Login != "alice" {
		t.Fatalf("result = %#v", result)
	}
}

func TestStaticTokenRejectsBlank(t *testing.T) {
	_, err := StaticToken(" ").Token(context.Background())
	if !errors.Is(err, ErrMissingToken) {
		t.Fatalf("err = %v", err)
	}
}

func hasRoute(contract Contract, method, path, auth string) bool {
	for _, route := range contract.Routes {
		if route.Method == method && route.Path == path && route.Auth == auth {
			return true
		}
	}
	return false
}

func testServiceContract() Contract {
	contract := BaseContract()
	contract.Apps = []AppSpec{{
		App: "examplecrawl",
		Queries: []QuerySpec{
			{Name: "example.items.search", Args: []string{"query"}},
		},
		IngestTables: []IngestTableSpec{
			{Name: "items", Columns: []string{"id", "title", "updated_at"}},
		},
		Capabilities: []string{"example.items.search"},
	}}
	return contract
}

func newTestClient(t *testing.T, opts Options) *Client {
	t.Helper()
	client, err := NewClient(opts)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return client
}

func TestBatchReadPreservesRequestInputs(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var sent []QueryRequest
			client, err := NewClient(Options{
				Endpoint:      "https://remote.test",
				TokenProvider: tokenProviderFunc(func(context.Context) (string, error) { return "test-token", nil }),
				HTTPClient: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					var body struct {
						Requests []QueryRequest `json:"requests"`
					}
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					sent = body.Requests
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"results":[]}`)), Header: make(http.Header)}, nil
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			requests := []QueryRequest{
				{App: "original-app", Archive: "original-archive", Name: "threads", Args: map[string]any{"topic": "archive"}},
				{Name: "messages", Limit: 5},
			}
			before, err := json.Marshal(requests)
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.BatchRead(context.Background(), " gitcrawl ", " shared ", requests)
			if (err != nil) != (status != http.StatusOK) {
				t.Fatalf("batch read status=%d err=%v", status, err)
			}
			if len(sent) != len(requests) {
				t.Fatalf("sent %d requests, want %d", len(sent), len(requests))
			}
			for _, query := range sent {
				if query.App != "gitcrawl" || query.Archive != "shared" {
					t.Errorf("sent unscoped query: %#v", query)
				}
			}
			after, err := json.Marshal(requests)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("batch read changed caller inputs: before=%s after=%s", before, after)
			}
		})
	}
}
