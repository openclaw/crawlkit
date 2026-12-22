package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/openclaw/crawlkit/remote"
)

func TestPreservationFileRangesReassembleOriginal(t *testing.T) {
	data := []byte("first volume\x00second volume\xff")
	source := filepath.Join(t.TempDir(), "source.pack")
	if err := os.WriteFile(source, data, 0o400); err != nil {
		t.Fatal(err)
	}
	digest := func(body []byte) string { sum := sha256.Sum256(body); return hex.EncodeToString(sum[:]) }
	objects := map[string][]byte{}
	chunkPuts := 0
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		sha := r.URL.Query().Get("sha256")
		if r.Header.Get("Authorization") != "Bearer range-test" {
			t.Error("missing credential")
		}
		key := r.URL.Path + "/" + sha
		if r.Method == http.MethodHead {
			body, ok := objects[key]
			if !ok {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.Header().Set("X-Preservation-SHA256", sha)
			return
		}
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			if digest(body) != sha {
				t.Error("wrong digest")
			}
			objects[key] = body
			if strings.HasSuffix(r.URL.Path, "/preservation-manifest") {
				_ = json.NewEncoder(w).Encode(map[string]any{"sha256": sha, "verification": "chunk-checksums", "restore_qualified": false})
			} else {
				chunkPuts++
				_ = json.NewEncoder(w).Encode(remote.PreservationChunk{SHA256: sha, Size: int64(len(body))})
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/preservation-chunk") {
			var manifest remote.PreservationManifest
			_ = json.Unmarshal(objects[strings.TrimSuffix(r.URL.Path, "preservation-chunk")+"preservation-manifest/"+sha], &manifest)
			index, _ := strconv.Atoi(r.URL.Query().Get("chunk"))
			key = r.URL.Path + "/" + manifest.Files[0].Chunks[index].SHA256
		}
		_, _ = w.Write(objects[key])
	}))
	defer server.Close()
	t.Setenv("CRAWL_REMOTE_TOKEN", "range-test")
	var restored []byte
	for i, span := range [][2]int{{0, 13}, {13, len(data) - 13}} {
		archive := "pack/" + strconv.Itoa(i)
		common := []string{"--endpoint", server.URL, "--app", "gitcrawl", "--archive", archive}
		var uploaded, resumed bytes.Buffer
		a := app{stdout: &uploaded, stderr: io.Discard}
		args := append([]string{"upload"}, common...)
		args = append(args, "--file-range", "part="+strconv.Itoa(span[0])+":"+strconv.Itoa(span[1])+":"+source, "--chunk-size", "4")
		if err := a.runPreservation(context.Background(), args); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		before := chunkPuts
		mu.Unlock()
		a.stdout = &resumed
		if err := a.runPreservation(context.Background(), append(args, "--resume")); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if chunkPuts != before {
			t.Error("resume retransmitted existing chunks")
		}
		mu.Unlock()
		var receipt, resumedReceipt remote.PreservationReceipt
		if err := json.Unmarshal(uploaded.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(resumed.Bytes(), &resumedReceipt); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(resumedReceipt, receipt) {
			t.Fatalf("resume receipt differs from upload: got %+v, want %+v", resumedReceipt, receipt)
		}
		if len(receipt.Manifest.Files) != 1 || receipt.Manifest.Files[0].SHA256 != digest(data[span[0]:span[0]+span[1]]) || receipt.RestoreQualified {
			t.Fatal("range receipt does not describe the exact section")
		}
		destination := filepath.Join(t.TempDir(), "restored")
		args = append([]string{"download"}, common...)
		args = append(args, "--manifest", receipt.ManifestSHA256, "--output", destination)
		if err := a.runPreservation(context.Background(), args); err != nil {
			t.Fatal(err)
		}
		part, err := os.ReadFile(filepath.Join(destination, "part"))
		if err != nil {
			t.Fatal(err)
		}
		restored = append(restored, part...)
	}
	if !bytes.Equal(restored, data) {
		t.Fatal("reassembled original changed")
	}
	if original, err := os.ReadFile(source); err != nil || !bytes.Equal(original, data) {
		t.Fatal("source changed")
	}
}

func TestPreservationArguments(t *testing.T) {
	common := []string{"--endpoint", "http://127.0.0.1:1", "--app", "discrawl", "--archive", "example"}
	tests := [][]string{
		nil, {"unknown"}, {"upload"}, {"upload", "--file", "backup"},
		{"upload", "--file", "=source"}, {"upload", "--file", "backup="},
		{"upload", "--file", "backup=source", "--chunk-size", "0"},
		{"upload", "--file", "backup=source", "--chunk-size", "67108865"},
		{"upload", "--file", "backup=source", "--timeout", "0s"},
		{"upload", "--file", "backup=source", "--token-env", ""},
		{"upload", "--file", "backup=source", "extra"},
		{"download", "--output", "new-output"},
		{"download", "--manifest", strings.Repeat("a", 64)},
		{"download", "--file", "backup=source"},
		{"inspect"},
		{"inspect", "--manifest", strings.Repeat("a", 64), "--output", "unused"},
		{"verify"},
		{"verify", "--manifest", strings.Repeat("a", 64), "--output", "unused"},
		{"upload", "--file-range", "part=0:1"},
		{"upload", "--file-range", "part=0:1:"},
		{"upload", "--file-range", "=0:1:source"},
		{"upload", "--file-range", "part=-1:1:source"},
		{"upload", "--file-range", "part=0:0:source"},
		{"upload", "--file-range", "part=0:9223372036854775808:source"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var full []string
			if len(args) > 0 {
				full = append(full, args[0])
				full = append(full, common...)
				full = append(full, args[1:]...)
			}
			var stdout bytes.Buffer
			a := app{stdout: &stdout, stderr: io.Discard}
			var usage usageError
			if err := a.runPreservation(context.Background(), full); !errors.As(err, &usage) {
				t.Fatalf("error = %v, want usage error", err)
			}
			if stdout.Len() != 0 {
				t.Fatalf("unexpected success output: %s", stdout.String())
			}
		})
	}
}

func TestPreservationVerifyStreamsAllContent(t *testing.T) {
	data := []byte("first-second")
	digest := func(body []byte) string { sum := sha256.Sum256(body); return hex.EncodeToString(sum[:]) }
	parts := [][]byte{data[:6], data[6:]}
	t.Setenv("PRESERVATION_VERIFY_TOKEN", "synthetic-verify-token")
	for _, mode := range []string{"valid", "chunk corruption", "whole corruption", "truncated chunk"} {
		t.Run(mode, func(t *testing.T) {
			manifest := remote.PreservationManifest{
				Version: 1, App: "discrawl", Archive: "checkpoint/example",
				Files: []remote.PreservationFile{{Path: "native.sqlite", SHA256: digest(data), Size: int64(len(data)),
					Chunks: []remote.PreservationChunk{{SHA256: digest(parts[0]), Size: int64(len(parts[0]))}, {SHA256: digest(parts[1]), Size: int64(len(parts[1]))}}}},
			}
			if mode == "whole corruption" {
				manifest.Files[0].SHA256 = digest([]byte("wrong whole hash"))
			}
			body, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			var chunks atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer synthetic-verify-token" || r.URL.Query().Get("sha256") != digest(body) {
					t.Error("unexpected request method, credential or manifest")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.URL.EscapedPath() {
				case "/v1/apps/discrawl/archives/checkpoint%2Fexample/preservation-manifest":
					_, _ = w.Write(body)
				case "/v1/apps/discrawl/archives/checkpoint%2Fexample/preservation-chunk":
					index, err := strconv.Atoi(r.URL.Query().Get("chunk"))
					if err != nil || index < 0 || index >= len(parts) || r.URL.Query().Get("file") != "0" {
						t.Error("unexpected chunk selection")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					chunks.Add(1)
					part := parts[index]
					if mode == "chunk corruption" {
						part = bytes.Repeat([]byte("x"), len(part))
					} else if mode == "truncated chunk" {
						part = part[:len(part)-1]
					}
					_, _ = w.Write(part)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			var stdout bytes.Buffer
			a := app{stdout: &stdout, stderr: io.Discard}
			err = a.runPreservation(context.Background(), []string{"verify", "--endpoint", server.URL,
				"--app", "discrawl", "--archive", manifest.Archive, "--manifest", digest(body),
				"--token-env", "PRESERVATION_VERIFY_TOKEN", "--timeout", "1s"})
			if mode != "valid" {
				if err == nil || chunks.Load() == 0 || stdout.Len() != 0 {
					t.Fatalf("error = %v, chunks = %d, output = %q", err, chunks.Load(), stdout.String())
				}
				return
			}
			if err != nil || chunks.Load() != int64(len(parts)) {
				t.Fatalf("error = %v, chunks = %d", err, chunks.Load())
			}
			var got struct {
				remote.PreservationReceipt
				FilesVerified bool `json:"files_verified"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(got.Manifest)
			if err != nil || !bytes.Equal(encoded, body) || got.ManifestSHA256 != digest(body) || !got.FilesVerified || got.RestoreQualified {
				t.Fatalf("unexpected content verification receipt: %s", stdout.String())
			}
		})
	}
}

func TestPreservationInspectReadsOnlyPinnedManifest(t *testing.T) {
	data := []byte("opaque backup")
	digest := func(body []byte) string { sum := sha256.Sum256(body); return hex.EncodeToString(sum[:]) }
	manifest := remote.PreservationManifest{
		Version: 1, App: "discrawl", Archive: "checkpoint/example",
		Files: []remote.PreservationFile{{Path: "native.sqlite", SHA256: digest(data), Size: int64(len(data)),
			Chunks: []remote.PreservationChunk{{SHA256: digest(data), Size: int64(len(data))}}}},
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRESERVATION_INSPECT_TOKEN", "synthetic-inspect-token")
	for _, mode := range []string{"manifest", "changed digest", "denied"} {
		t.Run(mode, func(t *testing.T) {
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/v1/apps/discrawl/archives/checkpoint%2Fexample/preservation-manifest" || r.URL.Query().Get("sha256") != digest(body) {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Header.Get("Authorization") != "Bearer synthetic-inspect-token" {
					t.Error("custom token environment was not used")
				}
				if mode == "denied" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				response := body
				if mode == "changed digest" {
					response = append(append([]byte(nil), body...), '\n')
				}
				_, _ = w.Write(response)
			}))
			defer server.Close()
			var stdout bytes.Buffer
			a := app{stdout: &stdout, stderr: io.Discard}
			err := a.runPreservation(context.Background(), []string{"inspect", "--endpoint", server.URL,
				"--app", "discrawl", "--archive", manifest.Archive, "--manifest", digest(body),
				"--token-env", "PRESERVATION_INSPECT_TOKEN", "--timeout", "1s"})
			if requests.Load() != 1 {
				t.Fatalf("requests = %d, want one manifest GET and no chunks", requests.Load())
			}
			if mode != "manifest" {
				if err == nil || stdout.Len() != 0 {
					t.Fatalf("error = %v, output = %q", err, stdout.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				remote.PreservationReceipt
				ManifestVerified bool `json:"manifest_verified"`
				FilesVerified    bool `json:"files_verified"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(got.Manifest)
			if err != nil || !bytes.Equal(encoded, body) || got.ManifestSHA256 != digest(body) || !got.ManifestVerified || got.FilesVerified || got.RestoreQualified {
				t.Fatalf("unexpected manifest receipt: %s", stdout.String())
			}
		})
	}
}

func TestPreservationDownloadRejectsExistingOutputBeforeRequest(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	t.Setenv("CRAWL_REMOTE_TOKEN", "synthetic-test-token")
	for _, kind := range []string{"directory", "file", "dangling symlink"} {
		t.Run(kind, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "existing")
			preserved := output
			switch kind {
			case "directory":
				if err := os.Mkdir(output, 0o700); err != nil {
					t.Fatal(err)
				}
				preserved = filepath.Join(output, "sentinel")
			case "dangling symlink":
				if runtime.GOOS == "windows" {
					t.Skip("symlink creation requires Windows privileges")
				}
				if err := os.Symlink("missing-target", output); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "dangling symlink" {
				if err := os.WriteFile(preserved, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stdout bytes.Buffer
			a := app{stdout: &stdout, stderr: io.Discard}
			err := a.runPreservation(context.Background(), []string{
				"download", "--endpoint", server.URL, "--app", "discrawl", "--archive", "example",
				"--manifest", strings.Repeat("a", 64), "--output", output,
			})
			if err == nil || !strings.Contains(err.Error(), "already exists") {
				t.Fatalf("error = %v", err)
			}
			if requests.Load() != 0 || stdout.Len() != 0 {
				t.Fatalf("requests = %d, output = %q", requests.Load(), stdout.String())
			}
			if kind == "dangling symlink" {
				if target, err := os.Readlink(output); err != nil || target != "missing-target" {
					t.Fatalf("symlink changed: %q, %v", target, err)
				}
			} else if body, err := os.ReadFile(preserved); err != nil || string(body) != "keep" {
				t.Fatalf("existing data changed: %q, %v", body, err)
			}
		})
	}
}

func TestPreservationDownloadRetainsPrivatePartialOutput(t *testing.T) {
	data := []byte("opaque backup")
	digest := func(body []byte) string { sum := sha256.Sum256(body); return hex.EncodeToString(sum[:]) }
	manifest := remote.PreservationManifest{
		Version: 1, App: "discrawl", Archive: "example",
		Files: []remote.PreservationFile{{
			Path: "native/backup.sqlite", SHA256: digest(data), Size: int64(len(data)),
			Chunks: []remote.PreservationChunk{{SHA256: digest(data), Size: int64(len(data))}},
		}},
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRESERVATION_TEST_TOKEN", "synthetic-test-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-test-token" {
			t.Error("custom token environment was not used")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/preservation-manifest"):
			_, _ = w.Write(body)
		case strings.HasSuffix(r.URL.Path, "/preservation-chunk"):
			_, _ = w.Write([]byte("broken"))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	output := filepath.Join(t.TempDir(), "download")
	var stdout bytes.Buffer
	a := app{stdout: &stdout, stderr: io.Discard}
	err = a.runPreservation(context.Background(), []string{
		"download", "--endpoint", server.URL, "--app", "discrawl", "--archive", "example",
		"--manifest", digest(body), "--output", output, "--token-env", "PRESERVATION_TEST_TOKEN",
	})
	if err == nil || !strings.Contains(err.Error(), "partial download retained at "+strconv.Quote(output)+":") || stdout.Len() != 0 {
		t.Fatalf("failed download error = %v, output = %q", err, stdout.String())
	}
	filePath := filepath.Join(output, "native", "backup.sqlite")
	if got, err := os.ReadFile(filePath); err != nil || string(got) != "broken" {
		t.Fatalf("retained data = %q, error = %v", got, err)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{output: 0o700, filepath.Dir(filePath): 0o700, filePath: 0o600} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != want {
				t.Fatalf("%s mode = %o, want %o", path, info.Mode().Perm(), want)
			}
		}
	}
}
