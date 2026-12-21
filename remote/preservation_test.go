package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func TestPreservationContractAcceptsOptionalAdminRoutes(t *testing.T) {
	contract := BaseContract()
	contract.Routes = append(contract.Routes, RouteSpec{Method: http.MethodGet, Path: "/v1/apps/:app/archives/:archive/preservation-manifest", Auth: AuthAdmin})
	if err := contract.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestPreservationRoundTrip(t *testing.T) {
	ctx := context.Background()
	input := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 255, 13, 10, 1}
	source := filepath.Join(t.TempDir(), "closed.sqlite.zst")
	if err := os.WriteFile(source, input, 0600); err != nil {
		t.Fatal(err)
	}
	sources := []PreservationSource{{Name: "native.sqlite.zst", Path: source}}
	manifest, err := PlanPreservation(ctx, "discrawl", "discrawl/example", sources, 4)
	if err != nil {
		t.Fatal(err)
	}
	objects := map[string][]byte{}
	puts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-test-token" {
			t.Error("missing auth")
			w.WriteHeader(403)
			return
		}
		if !strings.HasPrefix(r.URL.EscapedPath(), "/prefix/v1/apps/discrawl/archives/discrawl%2Fexample/") {
			t.Errorf("bad scoped route: %s", r.URL.EscapedPath())
		}
		digest := r.URL.Query().Get("sha256")
		key := r.URL.Path + "/" + digest
		if r.Method == http.MethodPut {
			if strings.HasSuffix(r.URL.Path, "preservation-chunk") && !r.URL.Query().Has("fixture-hop") {
				target := *r.URL
				query := target.Query()
				query.Set("fixture-hop", "1")
				target.RawQuery = query.Encode()
				http.Redirect(w, r, target.String(), http.StatusTemporaryRedirect)
				return
			}
			puts++
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if r.ContentLength != int64(len(body)) || preservationDigest(body) != digest {
				t.Error("upload length/digest mismatch")
			}
			if prior, ok := objects[key]; ok && !bytes.Equal(prior, body) {
				t.Error("immutable object changed")
			}
			objects[key] = body
			if strings.HasSuffix(r.URL.Path, "preservation-manifest") {
				_ = json.NewEncoder(w).Encode(map[string]any{"sha256": digest, "verification": "chunk-checksums", "restore_qualified": false})
			} else {
				_ = json.NewEncoder(w).Encode(PreservationChunk{SHA256: digest, Size: int64(len(body))})
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "preservation-chunk") {
			var m PreservationManifest
			mkey := strings.TrimSuffix(r.URL.Path, "preservation-chunk") + "preservation-manifest/" + digest
			if err := json.Unmarshal(objects[mkey], &m); err != nil {
				t.Error(err)
				w.WriteHeader(404)
				return
			}
			var index int
			if r.URL.Query().Get("file") != "0" {
				t.Error("missing file selector")
			}
			switch r.URL.Query().Get("chunk") {
			case "0":
				index = 0
			case "1":
				index = 1
			case "2":
				index = 2
			default:
				t.Error("bad chunk selector")
			}
			key = r.URL.Path + "/" + m.Files[0].Chunks[index].SHA256
		}
		body, ok := objects[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(body)
	}))
	defer server.Close()
	client, err := NewClient(Options{Endpoint: server.URL + "/prefix", TokenProvider: StaticToken("private-test-token")})
	if err != nil {
		t.Fatal(err)
	}
	var receipt PreservationReceipt
	for i := 0; i < 2; i++ {
		if i == 1 {
			client.httpClient.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/preservation-manifest") {
					manifest.Files[0].Path = "changed-during-request"
					manifest.Files[0].Chunks[0].Size++
				}
				return http.DefaultTransport.RoundTrip(req)
			})
		}
		receipt, err = client.UploadPreservation(ctx, manifest, sources)
		if err != nil {
			t.Fatal(err)
		}
		if receipt.RestoreQualified {
			t.Fatal("upload claimed a qualified restore")
		}
	}
	if puts != 8 || len(objects) != 4 {
		t.Fatalf("uploads=%d objects=%d", puts, len(objects))
	}
	var restored bytes.Buffer
	if err := client.DownloadPreservationFile(ctx, manifest.App, manifest.Archive, receipt.ManifestSHA256, 0, &restored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored.Bytes(), input) {
		t.Fatal("opaque bytes changed")
	}
	after, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(after, input) {
		t.Fatal("source changed")
	}
	manifest.Files[0].Path = "another-name"
	manifest.Files[0].Chunks[0].Size++
	encoded, err := json.Marshal(receipt.Manifest)
	if err != nil || preservationDigest(encoded) != receipt.ManifestSHA256 {
		t.Fatalf("changing the upload plan changed the acknowledged manifest: %v", err)
	}
}

func TestPreservationRejectsChangedSourceBeforeManifest(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("123456"), 0600); err != nil {
		t.Fatal(err)
	}
	sources := []PreservationSource{{Name: "backup", Path: source}}
	m, err := PlanPreservation(context.Background(), "gitcrawl", "example", sources, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("654321"), 0600); err != nil {
		t.Fatal(err)
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; w.WriteHeader(500) }))
	defer server.Close()
	c, _ := NewClient(Options{Endpoint: server.URL, TokenProvider: StaticToken("test")})
	if _, err := c.UploadPreservation(context.Background(), m, sources); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("got %v", err)
	}
	if requests != 0 {
		t.Fatal("sent changed source")
	}
}

func TestPreservationRejectsCorruptDownload(t *testing.T) {
	for _, corrupt := range []string{"chunk", "whole", "oversize", "manifest", "scope", "path"} {
		t.Run(corrupt, func(t *testing.T) {
			body := []byte("abc")
			m := PreservationManifest{Version: 1, App: "gitcrawl", Archive: "example", Files: []PreservationFile{{Path: "source", Size: 3, SHA256: preservationDigest(body), Chunks: []PreservationChunk{{Size: 3, SHA256: preservationDigest(body)}}}}}
			switch corrupt {
			case "whole":
				m.Files[0].SHA256 = strings.Repeat("0", 64)
			case "scope":
				m.Archive = "other"
			case "path":
				m.Files[0].Path = "../escape"
			}
			manifest, _ := json.Marshal(m)
			digest := preservationDigest(manifest)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "preservation-manifest") {
					if corrupt == "manifest" {
						manifest = append(manifest, ' ')
					}
					_, _ = w.Write(manifest)
					return
				}
				switch corrupt {
				case "chunk":
					body = []byte("xyz")
				case "oversize":
					body = []byte("abcdef")
				}
				_, _ = w.Write(body)
			}))
			defer server.Close()
			c, _ := NewClient(Options{Endpoint: server.URL, TokenProvider: StaticToken("test")})
			var out bytes.Buffer
			if err := c.DownloadPreservationFile(context.Background(), "gitcrawl", "example", digest, 0, &out); err == nil {
				t.Fatal("accepted corrupt download")
			}
			if out.Len() > 3 {
				t.Fatal("wrote beyond declared size")
			}
		})
	}
}

func TestPreservationPlanningRejectsAmbiguousPathsAndBounds(t *testing.T) {
	file := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(file, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"../escape"}, {"con"}, {"trailing."}, {"a", "A"}, {"a", "a/b"}, {"a/b", "a"}} {
		var sources []PreservationSource
		for _, name := range names {
			sources = append(sources, PreservationSource{Name: name, Path: file})
		}
		if _, err := PlanPreservation(context.Background(), "gitcrawl", "example", sources, 2); err == nil {
			t.Fatalf("accepted %v", names)
		}
	}
	for _, size := range []int64{0, PreservationChunkBytes + 1} {
		if _, err := PlanPreservation(context.Background(), "gitcrawl", "example", []PreservationSource{{Name: "a", Path: file}}, size); err == nil {
			t.Fatal("accepted invalid chunk size")
		}
	}
	if err := os.WriteFile(file, bytes.Repeat([]byte("x"), 257), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanPreservation(context.Background(), "gitcrawl", "example", []PreservationSource{{Name: "a", Path: file}}, 1); err == nil {
		t.Fatal("accepted overlarge plan")
	}
	t.Run("combined chunk limit before next source", func(t *testing.T) {
		dir := t.TempDir()
		second := filepath.Join(dir, "second")
		if err := os.WriteFile(second, bytes.Repeat([]byte("y"), 254), 0600); err != nil {
			t.Fatal(err)
		}
		sources := []PreservationSource{
			{Name: "a", Path: file},
			{Name: "b", Path: second},
		}
		manifest, err := PlanPreservation(context.Background(), "gitcrawl", "example", sources, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(manifest.Files) != 2 || len(manifest.Files[0].Chunks) != 129 || len(manifest.Files[1].Chunks) != 127 {
			t.Fatal("expected 129 and 127 chunks in the two-file plan")
		}
		if err := os.Truncate(second, 255); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, PreservationSource{Name: "c", Path: filepath.Join(dir, "missing")})
		_, err = PlanPreservation(context.Background(), "gitcrawl", "example", sources, 2)
		if err == nil || err.Error() != "preservation manifest exceeds 256 chunks" {
			t.Fatalf("expected combined chunk limit before opening the missing source, got %v", err)
		}
	})
}

func TestPreservationPlansBoundedSectionsOfLargerFiles(t *testing.T) {
	data := bytes.Repeat([]byte("abcdef"), 100)
	file := filepath.Join(t.TempDir(), "large.pack")
	if err := os.WriteFile(file, data, 0o400); err != nil {
		t.Fatal(err)
	}
	for _, span := range [][2]int64{{0, 3}, {257, 3}, {597, 3}} {
		source := PreservationSource{Name: "part", Path: file, Offset: span[0], Length: span[1]}
		manifest, err := PlanPreservation(context.Background(), "gitcrawl", "example", []PreservationSource{source}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got := manifest.Files[0]; got.Size != 3 || got.SHA256 != preservationDigest(data[span[0]:span[0]+span[1]]) {
			t.Fatalf("wrong section: %+v", got)
		}
	}
	for _, span := range [][2]int64{{-1, 1}, {0, -1}, {1, 0}, {599, 2}, {601, 1}, {1, 1<<63 - 1}} {
		source := PreservationSource{Name: "part", Path: file, Offset: span[0], Length: span[1]}
		if _, err := PlanPreservation(context.Background(), "gitcrawl", "example", []PreservationSource{source}, 1); err == nil {
			t.Fatalf("accepted out-of-bounds section %v", span)
		}
	}
}

func TestPreservationRejectsFalseReceipt(t *testing.T) {
	file := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(file, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	sources := []PreservationSource{{Name: "source", Path: file}}
	m, err := PlanPreservation(context.Background(), "gitcrawl", "example", sources, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"chunk", "manifest", "qualification"} {
		t.Run(bad, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				digest := r.URL.Query().Get("sha256")
				if strings.HasSuffix(r.URL.Path, "preservation-chunk") {
					if bad == "chunk" {
						digest = strings.Repeat("0", 64)
					}
					_ = json.NewEncoder(w).Encode(PreservationChunk{Size: 3, SHA256: digest})
					return
				}
				if bad == "manifest" {
					digest = strings.Repeat("0", 64)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"sha256": digest, "verification": "chunk-checksums", "restore_qualified": bad == "qualification"})
			}))
			defer server.Close()
			c, _ := NewClient(Options{Endpoint: server.URL, TokenProvider: StaticToken("test")})
			if _, err := c.UploadPreservation(context.Background(), m, sources); err == nil {
				t.Fatal("accepted false receipt")
			}
		})
	}
}

func TestPreservationResumeReusesOnlyVerifiedChunks(t *testing.T) {
	for _, mode := range []string{"partial", "all", "bad-size", "bad-hash", "denied", "unsupported", "changed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "source")
			if err := os.WriteFile(path, []byte("abcdef"), 0600); err != nil {
				t.Fatal(err)
			}
			sources := []PreservationSource{{Name: "source", Path: path}}
			m, err := PlanPreservation(ctx, "gitcrawl", "example", sources, 3)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "changed" {
				if err := os.WriteFile(path, []byte("xbcdef"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			heads, puts, manifests := 0, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer private-test-token" {
					t.Error("missing auth")
					w.WriteHeader(403)
					return
				}
				digest := r.URL.Query().Get("sha256")
				if r.Method == http.MethodHead {
					heads++
					if r.URL.EscapedPath() != "/v1/apps/gitcrawl/archives/example/preservation-chunk" {
						t.Error("wrong scope")
					}
					if mode == "denied" {
						w.WriteHeader(403)
						return
					}
					if mode == "unsupported" {
						w.WriteHeader(405)
						return
					}
					if mode == "partial" && digest == m.Files[0].Chunks[1].SHA256 {
						w.WriteHeader(404)
						return
					}
					size := 3
					if mode == "bad-size" {
						size = 2
					}
					if mode == "bad-hash" {
						digest = strings.Repeat("0", 64)
					}
					w.Header().Set("Content-Length", strconv.Itoa(size))
					w.Header().Set("X-Preservation-SHA256", digest)
					w.WriteHeader(200)
					return
				}
				if r.Method != http.MethodPut {
					t.Error("unexpected method")
					w.WriteHeader(400)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || preservationDigest(body) != digest {
					t.Error("bad body")
				}
				if strings.HasSuffix(r.URL.Path, "preservation-manifest") {
					manifests++
					_ = json.NewEncoder(w).Encode(map[string]any{"sha256": digest, "verification": "chunk-checksums", "restore_qualified": false})
				} else {
					puts++
					_ = json.NewEncoder(w).Encode(PreservationChunk{SHA256: digest, Size: int64(len(body))})
				}
			}))
			defer server.Close()
			c, err := NewClient(Options{Endpoint: server.URL, TokenProvider: StaticToken("private-test-token")})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.ResumePreservation(ctx, m, sources)
			if mode == "all" || mode == "partial" {
				wantPuts := 0
				if mode == "partial" {
					wantPuts = 1
				}
				if err != nil || heads != 2 || puts != wantPuts || manifests != 1 {
					t.Fatalf("err=%v heads=%d puts=%d manifests=%d", err, heads, puts, manifests)
				}
			} else if err == nil || puts != 0 || manifests != 0 {
				t.Fatalf("unsafe resume: err=%v puts=%d manifests=%d", err, puts, manifests)
			}
		})
	}
}

func TestDownloadPreservationPropagatesTailError(t *testing.T) {
	data := "abc"
	hash := preservationDigest([]byte(data))
	m := PreservationManifest{Version: 1, App: "gitcrawl", Archive: "example", Files: []PreservationFile{{
		Path: "source", Size: 3, SHA256: hash, Chunks: []PreservationChunk{{Size: 3, SHA256: hash}},
	}}}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		var r io.Reader = bytes.NewReader(body)
		if strings.HasSuffix(req.URL.Path, "/preservation-chunk") {
			r = io.MultiReader(strings.NewReader(data), iotest.ErrReader(context.Canceled))
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(r)}, nil
	})
	c, err := NewClient(Options{Endpoint: "https://remote.test", TokenProvider: StaticToken("test"), HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = c.DownloadPreservationFile(t.Context(), m.App, m.Archive, preservationDigest(body), 0, &out)
	if !errors.Is(err, context.Canceled) || out.String() != data {
		t.Fatalf("download = %q, %v", out.String(), err)
	}
}

type chunkTail struct {
	n   int
	err error
}

func (r chunkTail) Read(p []byte) (int, error) {
	if r.n > 0 {
		p[0] = 'x'
	}
	return r.n, r.err
}

func TestPreservationChunkEnd(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tail     io.Reader
		cause    error
		trailing bool
	}{
		{"empty", strings.NewReader(""), nil, false},
		{"byte and EOF", chunkTail{1, io.EOF}, nil, true},
		{"byte and error", chunkTail{1, context.Canceled}, context.Canceled, true},
		{"error", iotest.ErrReader(context.DeadlineExceeded), context.DeadlineExceeded, false},
		{"no progress", chunkTail{}, io.ErrNoProgress, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyChunkEnd(t.Context(), tc.tail)
			if tc.cause == nil && !tc.trailing {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || (tc.cause != nil && !errors.Is(err, tc.cause)) || (tc.trailing && !strings.Contains(err.Error(), "trailing")) {
				t.Errorf("unexpected tail error: %v", err)
			}
		})
	}
}
