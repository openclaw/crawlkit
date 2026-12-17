package vector

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSearchExact(t *testing.T) {
	minScore := 0.01
	results, err := Search(t.Context(), []float32{1, 0}, []SearchCandidate[string]{
		{Item: "b", Vector: []float32{0.5, 0}},
		{Item: "a", Vector: []float32{0.5, 0}},
		{Item: "c", Vector: []float32{0, 1}},
		{Item: "excluded", Vector: []float32{1, 0}},
		{Item: "bad-dim", Vector: []float32{1}},
		{Item: "bad-zero", Vector: []float32{0, 0}},
		{Item: "bad-float", Vector: []float32{float32(math.NaN()), 0}},
	}, SearchOptions[string]{
		Limit:         2,
		MinScore:      &minScore,
		Exclude:       func(value string) bool { return value == "excluded" },
		TieLess:       func(left, right string) bool { return left < right },
		InvalidVector: InvalidVectorSkip,
	})
	require.NoError(t, err)
	require.Equal(t, []SearchResult[string]{
		{Item: "a", Score: 1},
		{Item: "b", Score: 1},
	}, results)
}

func TestSearchExactErrorsOnInvalidCandidateByDefault(t *testing.T) {
	_, err := Search(t.Context(), []float32{1, 0}, []SearchCandidate[string]{
		{Item: "bad", Vector: []float32{1}},
	}, SearchOptions[string]{})
	require.ErrorContains(t, err, "dimensions mismatch")
}

func TestSearchRejectsInvalidQuery(t *testing.T) {
	_, err := Search(t.Context(), nil, nil, SearchOptions[string]{})
	require.ErrorContains(t, err, "query vector is empty")
	_, err = Search(t.Context(), []float32{0, 0}, nil, SearchOptions[string]{})
	require.ErrorContains(t, err, "query vector is zero")
	_, err = Search(t.Context(), []float32{float32(math.Inf(1)), 0}, nil, SearchOptions[string]{})
	require.ErrorContains(t, err, "non-finite")
}

func TestSearchExactHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Search(ctx, []float32{1, 0}, []SearchCandidate[string]{
		{Item: "first", Vector: []float32{1, 0}},
	}, SearchOptions[string]{})
	require.ErrorContains(t, err, context.Canceled.Error())
}

func TestSearchTurboVecHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Search(ctx, []float32{1, 0, 0, 0, 0, 0, 0, 0}, nil, SearchOptions[string]{
		Backend: BackendTurboVec,
	})
	require.ErrorIs(t, err, context.Canceled)
}

func TestSearchTurboVecBridge(t *testing.T) {
	t.Setenv("CRAWLKIT_TEST_TURBOVEC_HELPER", "normal")
	results, err := Search(t.Context(), []float32{2, 0, 0, 0, 0, 0, 0, 0}, []SearchCandidate[string]{
		{Item: "first", Vector: []float32{100, 0, 0, 0, 0, 0, 0, 0}},
		{Item: "second", Vector: []float32{80, 20, 0, 0, 0, 0, 0, 0}},
	}, SearchOptions[string]{
		Backend: BackendTurboVec,
		Limit:   2,
		TurboVec: TurboVecOptions{
			Command: []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, []SearchResult[string]{
		{Item: "second", Score: 0.9},
		{Item: "first", Score: 0.8},
	}, results)

	_, err = Search(t.Context(), []float32{2, 0, 0, 0, 0, 0, 0, 0}, []SearchCandidate[string]{
		{Item: "first", Vector: []float32{100, 0, 0, 0, 0, 0, 0, 0}},
	}, SearchOptions[string]{
		Backend: BackendTurboVec,
		Limit:   1,
		TurboVec: TurboVecOptions{
			BitWidth: 3,
			Command:  []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"},
		},
	})
	require.NoError(t, err)
}

func TestSearchTurboVecSortsAndBreaksTies(t *testing.T) {
	t.Setenv("CRAWLKIT_TEST_TURBOVEC_HELPER", "unsorted")
	results, err := Search(t.Context(), []float32{1, 0, 0, 0, 0, 0, 0, 0}, []SearchCandidate[string]{
		{Item: "b", Vector: []float32{1, 0, 0, 0, 0, 0, 0, 0}},
		{Item: "a", Vector: []float32{0.9, 0.1, 0, 0, 0, 0, 0, 0}},
		{Item: "c", Vector: []float32{0.8, 0.2, 0, 0, 0, 0, 0, 0}},
	}, SearchOptions[string]{
		Backend: BackendTurboVec,
		Limit:   2,
		TieLess: func(left, right string) bool { return left < right },
		TurboVec: TurboVecOptions{
			Command: []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, []SearchResult[string]{
		{Item: "a", Score: 1},
		{Item: "b", Score: 1},
	}, results)
}

func TestSearchTurboVecRejectsBadBridgeResults(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{name: "duplicate", want: "duplicate"},
		{name: "out-of-range", want: "outside"},
		{name: `raw:{"results":[{"score":0.8}]}`, want: "index and score"},
		{name: `raw:{"results":[{"index":0,"score":null}]}`, want: "index and score"},
		{name: `raw:{"results":[null]}`, want: "index and score"},
		{name: `raw:{"results":[{"index":0}],"results":[{"score":0.9}]}`, want: "duplicate results"},
		{name: `raw:{"results":[],"RESULTS":[]}`, want: "duplicate results"},
		{name: `raw:{}`, want: "results array"},
		{name: `raw:{"results":null}`, want: "results array"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CRAWLKIT_TEST_TURBOVEC_HELPER", tc.name)
			_, err := Search(t.Context(), []float32{1, 0, 0, 0, 0, 0, 0, 0}, []SearchCandidate[string]{
				{Item: "first", Vector: []float32{1, 0, 0, 0, 0, 0, 0, 0}},
				{Item: "second", Vector: []float32{0.8, 0.2, 0, 0, 0, 0, 0, 0}},
			}, SearchOptions[string]{
				Backend: BackendTurboVec,
				Limit:   2,
				TurboVec: TurboVecOptions{
					Command: []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"},
				},
			})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestSearchTurboVecAcceptsExplicitZeroAndEmptyResults(t *testing.T) {
	query := []float32{1, 0, 0, 0, 0, 0, 0, 0}
	for _, tc := range []struct {
		reply string
		count int
	}{{`{"results":[]}`, 0}, {`{"results":[{"index":0,"score":0}]}`, 1}} {
		t.Setenv("CRAWLKIT_TEST_TURBOVEC_HELPER", "raw:"+tc.reply)
		got, err := Search(t.Context(), query, []SearchCandidate[string]{{Item: "first", Vector: query}},
			SearchOptions[string]{Backend: BackendTurboVec, Limit: 1,
				TurboVec: TurboVecOptions{Command: []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"}}})
		require.NoError(t, err)
		require.Len(t, got, tc.count)
		if len(got) > 0 && (got[0].Item != "first" || got[0].Score != 0) {
			t.Fatalf("unexpected zero result %+v", got)
		}
	}
}

func TestSearchTurboVecRejectsUnsupportedDimensions(t *testing.T) {
	_, err := Search(t.Context(), []float32{1, 0}, []SearchCandidate[string]{
		{Item: "first", Vector: []float32{1, 0}},
	}, SearchOptions[string]{Backend: BackendTurboVec})
	require.ErrorContains(t, err, "positive multiple of 8")

	tooWide := make([]float32, MaxTurboVecDimensions+8)
	tooWide[0] = 1
	_, err = Search(t.Context(), tooWide, []SearchCandidate[string]{
		{Item: "first", Vector: tooWide},
	}, SearchOptions[string]{Backend: BackendTurboVec})
	require.ErrorContains(t, err, "<= 8192")
}

func TestRunTurboVecLimitsAndErrors(t *testing.T) {
	_, err := runTurboVec(t.Context(), TurboVecOptions{Command: []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"}, MaxInputBytes: 10}, turboVecRequest{
		Dimensions: 8,
		BitWidth:   4,
		Limit:      1,
		Query:      []float32{1, 0, 0, 0, 0, 0, 0, 0},
		Vectors:    [][]float32{{1, 0, 0, 0, 0, 0, 0, 0}},
	})
	require.ErrorContains(t, err, "over max")

	_, err = runTurboVec(t.Context(), TurboVecOptions{Command: []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"}, MaxOutputBytes: 10}, turboVecRequest{
		Dimensions: 8,
		BitWidth:   4,
		Limit:      1,
		Query:      []float32{1, 0, 0, 0, 0, 0, 0, 0},
		Vectors:    [][]float32{{1, 0, 0, 0, 0, 0, 0, 0}},
	})
	require.ErrorContains(t, err, "response estimate")

	t.Setenv("CRAWLKIT_TEST_TURBOVEC_HELPER", "sleep")
	_, err = runTurboVec(t.Context(), TurboVecOptions{Timeout: time.Millisecond, Command: []string{os.Args[0], "-test.run=TestTurboVecHelperProcess", "--"}}, turboVecRequest{
		Dimensions: 8,
		BitWidth:   4,
		Limit:      1,
		Query:      []float32{1, 0, 0, 0, 0, 0, 0, 0},
		Vectors:    [][]float32{{1, 0, 0, 0, 0, 0, 0, 0}},
	})
	require.ErrorContains(t, err, "timed out")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	_, err = runTurboVec(t.Context(), TurboVecOptions{Command: []string{"/path/to/missing/turbovec-helper"}}, turboVecRequest{})
	require.ErrorContains(t, err, "run turbovec bridge")
}

func TestTurboVecDefaultCommandUsesSafePythonMode(t *testing.T) {
	python := filepath.Join(t.TempDir(), "python3")
	command, defaultCommand, err := turboVecCommand(TurboVecOptions{Python: python})
	require.NoError(t, err)
	require.Equal(t, []string{python, "-E", "-c", turboVecBridgeScript}, command)
	require.Equal(t, true, defaultCommand)
}

func TestTurboVecDefaultCommandRejectsRelativePythonPath(t *testing.T) {
	dir := t.TempDir()
	python := filepath.Join(dir, "python")
	if err := os.WriteFile(python, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatalf("write python shim: %v", err)
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	defer func() {
		if err := os.Chdir(cwd); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
	}()
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	_, _, err = turboVecCommand(TurboVecOptions{Python: "./python"})
	require.ErrorContains(t, err, "must be absolute or resolved from PATH")
}

func TestTurboVecTieLessRequiresBoundedCandidateSet(t *testing.T) {
	candidates := make([]SearchCandidate[string], turboVecMaxTieCandidates+1)
	for i := range candidates {
		candidates[i] = SearchCandidate[string]{Item: "item", Vector: []float32{1, 0, 0, 0, 0, 0, 0, 0}}
	}
	_, err := Search(t.Context(), []float32{1, 0, 0, 0, 0, 0, 0, 0}, candidates, SearchOptions[string]{
		Backend: BackendTurboVec,
		Limit:   2,
		TieLess: func(left, right string) bool { return left < right },
	})
	require.ErrorContains(t, err, "TieLess requires fetching all")
}

func TestSearchTurboVecRealPython(t *testing.T) {
	if os.Getenv("CRAWLKIT_TURBOVEC_INTEGRATION") != "1" {
		t.Skip("set CRAWLKIT_TURBOVEC_INTEGRATION=1 with turbovec installed")
	}
	results, err := Search(t.Context(), []float32{1, 0, 0, 0, 0, 0, 0, 0}, []SearchCandidate[string]{
		{Item: "first", Vector: []float32{1, 0, 0, 0, 0, 0, 0, 0}},
		{Item: "second", Vector: []float32{0.8, 0.2, 0, 0, 0, 0, 0, 0}},
		{Item: "third", Vector: []float32{0, 1, 0, 0, 0, 0, 0, 0}},
	}, SearchOptions[string]{Backend: BackendTurboVec, Limit: 2})
	require.NoError(t, err)
	require.Len(t, results, 2)
	require.Equal(t, "first", results[0].Item)
	require.Equal(t, "second", results[1].Item)
}

func TestTurboVecHelperProcess(t *testing.T) {
	mode := os.Getenv("CRAWLKIT_TEST_TURBOVEC_HELPER")
	if mode == "" {
		return
	}
	if mode == "sleep" {
		time.Sleep(time.Second)
	}

	var request turboVecRequest
	if err := json.NewDecoder(os.Stdin).Decode(&request); err != nil {
		panic(err)
	}
	if request.Dimensions != 8 || (request.BitWidth != 3 && request.BitWidth != 4) || request.Limit < 1 || len(request.Vectors) < 1 {
		panic("unexpected turbovec request")
	}
	requireUnitVector(request.Query)
	for _, vector := range request.Vectors {
		requireUnitVector(vector)
	}
	if raw, ok := strings.CutPrefix(mode, "raw:"); ok {
		if _, err := os.Stdout.WriteString(raw); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	result := func(index int, score float64) turboVecResult { return turboVecResult{Index: &index, Score: &score} }
	response := turboVecResponse{}
	switch mode {
	case "normal", "sleep":
		if len(request.Vectors) == 1 {
			response.Results = []turboVecResult{result(0, 0.9)}
		} else {
			response.Results = []turboVecResult{result(1, 0.9), result(0, 0.8)}
		}
	case "unsorted":
		response.Results = []turboVecResult{result(2, 0.2), result(1, 1), result(0, 1)}
	case "duplicate":
		response.Results = []turboVecResult{result(0, 1), result(0, 0.9)}
	case "out-of-range":
		response.Results = []turboVecResult{result(99, 1)}
	default:
		panic("unknown helper mode")
	}
	if len(response.Results) > request.Limit {
		response.Results = response.Results[:request.Limit]
	}
	if err := json.NewEncoder(os.Stdout).Encode(response); err != nil {
		panic(err)
	}
	os.Exit(0)
}

func requireUnitVector(values []float32) {
	norm := Norm(values)
	if math.Abs(norm-1) > 0.0001 {
		panic("expected unit vector")
	}
	for _, value := range values {
		if value <= -1e16 || value >= 1e16 {
			panic("turbovec payload magnitude too large")
		}
	}
}

func TestExactSearchIncludesSelfAtUnitCutoff(t *testing.T) {
	one := 1.0
	for _, query := range [][]float32{{1, 1}, {1, 1, 1}, {1e30, 1e-30}, {1e-30, -1e-30}} {
		copyOfQuery := append([]float32(nil), query...)
		other := append([]float32(nil), query...)
		other[0] = -other[0]
		got, err := Search(t.Context(), query, []SearchCandidate[string]{
			{Item: "other", Vector: other}, {Item: "self", Vector: copyOfQuery},
		}, SearchOptions[string]{MinScore: &one})
		if err != nil || len(got) != 1 || got[0].Item != "self" || got[0].Score != 1 {
			t.Fatalf("query %v: results %+v, error %v", query, got, err)
		}
	}
	score, err := CosineSimilarity([]float32{1, 1, 1}, math.Sqrt(3), []float32{-1, -1, -1})
	if err != nil || score < -1 || score > 1 {
		t.Fatalf("out-of-range cosine %v, error %v", score, err)
	}
}

func TestExactSearchIncludesScaledVectorsAtUnitCutoff(t *testing.T) {
	one := 1.0
	query := []float32{0, 1, 1}
	inputs := [][]float32{{0, 2, 2}, {0, 2, 2.001}, {0, -2, -2}, {1, 2, 2}}
	var candidates []SearchCandidate[int]
	for i, input := range inputs {
		blob, err := EncodeFloat32(input)
		if err != nil {
			t.Fatal(err)
		}
		v, err := DecodeFloat32(blob)
		if err != nil {
			t.Fatal(err)
		}
		candidates = append(candidates, SearchCandidate[int]{Item: i, Vector: v})
	}
	found, err := Search(t.Context(), query, candidates, SearchOptions[int]{MinScore: &one})
	if err != nil || len(found) != 1 || found[0].Item != 0 || found[0].Score != 1 {
		t.Fatalf("unit cutoff returned %+v, error %v", found, err)
	}
	score, err := CosineSimilarity(query, Norm(query), inputs[2])
	if err != nil || score != -1 {
		t.Fatalf("opposite direction: %v, %v", score, err)
	}
	score, err = CosineSimilarity(query, 2*Norm(query), inputs[0])
	if err != nil || math.Abs(score-0.5) > 1e-12 {
		t.Fatalf("supplied query norm: %v, %v", score, err)
	}
}

func TestSearchExactValidatesPastLimit(t *testing.T) {
	query := make([]float32, 129)
	query[0] = 1
	for _, tc := range []struct {
		value float32
		index int
	}{
		{float32(math.Inf(1)), 0},
		{float32(math.Inf(-1)), 64},
		{float32(math.NaN()), 128},
	} {
		bad := slices.Clone(query)
		bad[tc.index] = tc.value
		candidates := []SearchCandidate[int]{{Item: 1, Vector: query}, {Item: 2, Vector: bad}, {Item: 0, Vector: query}}
		opts := SearchOptions[int]{Limit: 1, TieLess: func(a, b int) bool { return a < b }}
		_, err := Search(t.Context(), query, candidates, opts)
		require.ErrorContains(t, err, fmt.Sprintf("candidate vector contains non-finite value at index %d", tc.index))
		opts.InvalidVector = InvalidVectorSkip
		got, err := Search(t.Context(), query, candidates, opts)
		require.NoError(t, err)
		require.Equal(t, []SearchResult[int]{{Item: 0, Score: 1}}, got)
	}
	for _, tc := range []struct {
		vector  []float32
		message string
	}{
		{nil, "candidate vector is empty"},
		{[]float32{1}, "dimensions mismatch: got 1 want 129"},
		{make([]float32, len(query)), "candidate vector is zero"},
	} {
		_, err := Search(t.Context(), query, []SearchCandidate[int]{{Vector: query}, {Vector: tc.vector}}, SearchOptions[int]{Limit: 1})
		require.ErrorContains(t, err, tc.message)
	}
}
