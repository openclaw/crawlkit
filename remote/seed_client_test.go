package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

type seedClientCase[P any] struct {
	app, archive, binding, id string
	plan                      *P
	send                      func(context.Context, *Client, string, *P, string, []byte) (SeedReceipt, error)
}

func (tc seedClientCase[P]) checkReplay(t *testing.T, manifest []byte, chunks [][]byte, complete []byte) {
	t.Helper()
	bodies := [][]byte{manifest, chunks[0], chunks[1], complete}
	kinds := []string{"begin", "0", "1", "complete"}
	calls := 0
	client := changeClient(t, func(w http.ResponseWriter, r *http.Request) {
		index := calls / 2
		replay := calls%2 == 1
		calls++
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, bodies[index]) || r.ContentLength != int64(len(body)) {
			t.Error("persisted bytes changed")
		}
		wantPath := "/v1/apps/" + tc.app + "/archives/fixture%2Farchive/seeds"
		if index > 0 {
			wantPath += "/" + tc.id + "/"
			if index < 3 {
				wantPath += "chunks/"
			}
			wantPath += kinds[index]
		}
		if r.Method != http.MethodPost || r.URL.EscapedPath() != wantPath || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("wrong seed authenticated route")
		}
		id := seedBatchID(tc.id, kinds[index])
		_ = json.NewEncoder(w).Encode(SeedReceipt{App: tc.app, Archive: tc.archive, BindingID: tc.binding, BatchID: id, Cursor: id,
			PayloadSHA256: seedDigest(body), Sequence: strconv.Itoa(index + 1), Replayed: replay})
	})
	for i, kind := range kinds {
		for replay := 0; replay < 2; replay++ {
			r, err := tc.send(context.Background(), client, tc.archive, tc.plan, kind, bodies[i])
			if err != nil || r.Replayed != (replay == 1) || r.Sequence != strconv.Itoa(i+1) {
				t.Fatalf("receipt/replay: %+v %v", r, err)
			}
		}
	}
	if calls != 8 {
		t.Fatal("hidden retry")
	}
	for _, route := range BaseContract().Routes {
		if strings.Contains(route.Path, "/seeds") {
			t.Fatal("seed receiver advertised")
		}
	}
}

func (tc seedClientCase[P]) checkFailures(t *testing.T, manifest, chunk, complete []byte) {
	t.Helper()
	guarded, err := NewClient(Options{Endpoint: "https://remote.test", TokenProvider: tokenProviderFunc(func(context.Context) (string, error) {
		t.Fatal("invalid request reached credential provider")
		return "", nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	for kind, body := range map[string][]byte{"begin": manifest, "0": chunk, "complete": complete} {
		if _, err := tc.send(context.Background(), guarded, "wrong-archive", tc.plan, kind, body); err == nil {
			t.Fatal("route mismatch accepted")
		}
		if _, err := tc.send(context.Background(), guarded, tc.archive, nil, kind, body); err == nil {
			t.Fatal("missing plan accepted")
		}
		if _, err := tc.send(context.Background(), guarded, tc.archive, tc.plan, kind, []byte(`{}`)); err == nil {
			t.Fatal("invalid request accepted")
		}
		for _, field := range []string{"app", "archive", "binding_id", "batch_id", "payload_sha256", "cursor", "sequence"} {
			t.Run(kind+"/"+field, func(t *testing.T) {
				client := changeClient(t, func(w http.ResponseWriter, r *http.Request) {
					id := seedBatchID(tc.id, kind)
					response := map[string]any{"app": tc.app, "archive": tc.archive, "binding_id": tc.binding, "batch_id": id, "payload_sha256": seedDigest(body), "cursor": id, "sequence": "1", "replayed": false}
					response[field] = "0"
					_ = json.NewEncoder(w).Encode(response)
				})
				if got, err := tc.send(context.Background(), client, tc.archive, tc.plan, kind, body); err == nil || got != (SeedReceipt{}) {
					t.Fatal("mismatched receipt accepted")
				}
			})
		}
		calls := 0
		client := changeClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"code":"cursor_conflict"}`)
		})
		_, err := tc.send(context.Background(), client, tc.archive, tc.plan, kind, body)
		var remoteErr *Error
		if !errors.As(err, &remoteErr) || remoteErr.Status != 409 || calls != 1 {
			t.Fatal("conflict hidden or retried")
		}
	}
	if _, err := tc.send(context.Background(), guarded, tc.archive, tc.plan, "begin", append(manifest, ' ')); err == nil {
		t.Fatal("changed manifest bytes accepted")
	}
}

func TestSeedProtocolIsolation(t *testing.T) {
	gh, gitChunks := githubSeedFixture(t)
	slack, slackChunks := seedFixture(t)
	gitPlan, _ := githubSeedPlan(t, gh)
	slackPlan, _ := seedPlan(t, slack)

	if _, err := DecodeSlackSeedChunk(gitChunks[0]); err == nil {
		t.Fatal("Slack accepted a GitHub chunk")
	}
	if _, err := DecodeGitHubSeedChunk(slackChunks[0]); err == nil {
		t.Fatal("GitHub accepted a Slack chunk")
	}
	if _, err := DecodeSlackSeedComplete(githubSeedCompletion(t, gitPlan)); err == nil {
		t.Fatal("Slack accepted a GitHub completion")
	}
	if _, err := DecodeGitHubSeedComplete(seedCompletion(t, slackPlan)); err == nil {
		t.Fatal("GitHub accepted a Slack completion")
	}
}

func checkSeedJSON[T any](t *testing.T, kind, contract string, body []byte, decode func([]byte) (T, error), nested ...string) {
	t.Helper()
	valid := string(body)
	cases := map[string]string{
		"unknown":           strings.Replace(valid, `"contract":`, `"private_path":"secret","contract":`, 1),
		"duplicate":         strings.Replace(valid, `"contract":`, `"contract":"`+contract+`","contract":`, 1),
		"case alias":        strings.Replace(valid, `"contract":`, `"Contract":`, 1),
		"escaped duplicate": strings.Replace(valid, `"contract":`, `"contr\u0061ct":"`+contract+`","contract":`, 1),
		"missing":           strings.Replace(valid, `"contract":"`+contract+`",`, "", 1),
		"null":              strings.Replace(valid, `"contract":"`+contract+`"`, `"contract":null`, 1),
		"UTF8":              strings.Replace(valid, "fixture-binding", string([]byte{0xff}), 1),
		"surrogate":         strings.Replace(valid, "fixture-binding", `\ud800`, 1),
		"short escape":      `{"contract":"\u0"}`,
		"trailing slash":    `{"contract":"\`,
		"trailing object":   valid + `{}`,
		"oversize":          strings.Repeat(" ", MaxChangeBytes) + valid,
	}
	if kind == "chunk" {
		cases["explicit null scalar value"] = strings.Replace(valid, `"kind":"null"`, `"kind":"null","value":null`, 1)
		cases["integer overflow"] = strings.Replace(valid, `"9223372036854775807"`, `"9223372036854775808"`, 1)
		cases["integer number coercion"] = strings.Replace(valid, `"9223372036854775807"`, `9223372036854775807`, 1)
		cases["invalid scalar UTF8"] = strings.Replace(valid, "☃", string([]byte{0xff}), 1)
	}
	for _, field := range nested {
		cases[field+" duplicate"] = strings.Replace(valid, field, field+","+field, 1)
		cases[field+" unknown"] = strings.Replace(valid, field, field+`,"extra":false`, 1)
	}
	for name, invalid := range cases {
		t.Run(kind+"/"+name, func(t *testing.T) {
			if invalid == valid {
				t.Fatal("mutation left seed unchanged")
			}
			if _, err := decode([]byte(invalid)); err == nil {
				t.Fatal("invalid JSON accepted")
			}
		})
	}
}

func TestDirectSeedValidationWithoutPlan(t *testing.T) {
	ghManifest, ghChunks := githubSeedFixture(t)
	gh, _ := githubSeedPlan(t, ghManifest)
	slackManifest, slackChunks := seedFixture(t)
	slack, _ := seedPlan(t, slackManifest)
	for _, p := range []*GitHubSeedPlan{nil, {}} {
		if _, err := p.ValidateChunk(nil); err == nil || err.Error() != "change payload requires an object" {
			t.Fatalf("malformed chunk error = %v", err)
		}
		if _, err := p.ValidateComplete(nil); err == nil || err.Error() != "change payload requires an object" {
			t.Fatalf("malformed completion error = %v", err)
		}
		if _, err := p.ValidateChunk(ghChunks[0]); err == nil {
			t.Fatal("GitHub accepted a chunk without a plan")
		}
		if _, err := p.ValidateComplete(githubSeedCompletion(t, gh)); err == nil {
			t.Fatal("GitHub accepted completion without a plan")
		}
	}
	for _, p := range []*SlackSeedPlan{nil, {}} {
		if _, err := p.ValidateChunk(nil); err == nil || err.Error() != "change payload requires an object" {
			t.Fatalf("malformed chunk error = %v", err)
		}
		if _, err := p.ValidateComplete(nil); err == nil || err.Error() != "change payload requires an object" {
			t.Fatalf("malformed completion error = %v", err)
		}
		if _, err := p.ValidateChunk(slackChunks[0]); err == nil {
			t.Fatal("Slack accepted a chunk without a plan")
		}
		if _, err := p.ValidateComplete(seedCompletion(t, slack)); err == nil {
			t.Fatal("Slack accepted completion without a plan")
		}
	}
}

func mismatchSeedDescriptor(t *testing.T, tables []SeedTable, mismatch string) {
	t.Helper()
	first := &tables[0]
	switch mismatch {
	case "table":
		nextName := tables[1].Name
		tables[1] = *first
		tables[1].Name = nextName
		*first = SeedTable{Name: first.Name, Rows: "0", SHA256: seedDigest(nil), Chunks: []SeedChunkInfo{}}
	case "count":
		first.Chunks[0].Rows = 1
		first.Rows = "1"
	case "size":
		first.Chunks[0].Bytes++
	case "hash":
		first.Chunks[0].SHA256 = strings.Repeat("0", 64)
		first.SHA256 = seedTableHash(first.Chunks)
	default:
		t.Fatalf("unknown mismatch %q", mismatch)
	}
}

func checkChunkLimit[T any](t *testing.T, encode func(string) ([]byte, error), decode func([]byte) (T, error)) {
	t.Helper()
	base, err := encode("")
	if err != nil {
		t.Fatal(err)
	}
	body, err := encode(strings.Repeat("x", MaxChangeBytes-len(base)))
	if err != nil || len(body) != MaxChangeBytes {
		t.Fatalf("exact limit: bytes=%d err=%v", len(body), err)
	}
	if _, err := decode(append(body, ' ')); err == nil {
		t.Fatal("oversized chunk decoded")
	}
	if _, err := encode(strings.Repeat("\x00", MaxChangeBytes/5)); err == nil {
		t.Fatal("JSON escaping exceeded body limit")
	}
}

func checkCompletionMismatch[T any](t *testing.T, body []byte, validate func([]byte) (T, error)) {
	t.Helper()
	for _, field := range []string{"archive", "binding_id", "seed_id", "manifest_sha256", "expected_cursor"} {
		var fields map[string]string
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		fields[field] = strings.Repeat("0", len(fields[field]))
		mutated, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := validate(mutated); err == nil {
			t.Fatalf("completion %s mismatch accepted", field)
		}
	}
}
