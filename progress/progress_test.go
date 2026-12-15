package progress

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTrackerLogsCIStablePercentLines(t *testing.T) {
	var out bytes.Buffer
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	logger := testLogger(&out)

	tracker := New(logger, Options{
		Name:     "sync",
		Unit:     "channels",
		Total:    4,
		MinDelta: 2,
		Attrs:    []any{"source", "api"},
		Now:      func() time.Time { return now },
	})
	tracker.Add(1)
	tracker.Add(1, "phase", "messages")
	tracker.Finish(nil)

	logs := out.String()
	if strings.Count(logs, `msg="sync progress"`) != 3 {
		t.Fatalf("expected start, threshold, and finish lines:\n%s", logs)
	}
	for _, want := range []string{
		`state=started`,
		`state=progress`,
		`state=finished`,
		`unit=channels`,
		`done=2`,
		`total=4`,
		`percent=50.0`,
		`completion=50.0%`,
		`source=api`,
		`phase=messages`,
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing %q in logs:\n%s", want, logs)
		}
	}
}

func TestTrackerFinishReportsFailure(t *testing.T) {
	var out bytes.Buffer
	logger := testLogger(&out)
	tracker := New(logger, Options{Name: "import", Total: 10})

	tracker.Set(3)
	tracker.Finish(errors.New("boom"))

	logs := out.String()
	for _, want := range []string{`state=failed`, `done=3`, `percent=30.0`, `err=boom`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing %q in logs:\n%s", want, logs)
		}
	}
}

func TestTrackerAddIsAtomic(t *testing.T) {
	var out bytes.Buffer
	tracker := New(testLogger(&out), Options{Name: "sync", Total: 100, MinDelta: 1000})
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tracker.Add(1)
		}()
	}
	wg.Wait()
	if got := tracker.current(); got != 100 {
		t.Fatalf("done = %d, want 100", got)
	}
}

func TestConcurrentFinishCapturesAConsistentCount(t *testing.T) {
	failure := errors.New("stopped")
	for range 32 {
		var out bytes.Buffer
		tracker := New(slog.New(slog.NewJSONHandler(&out, nil)), Options{Total: 10})
		start := make(chan struct{})
		var group sync.WaitGroup
		group.Go(func() { <-start; tracker.Add(1) })
		group.Go(func() { <-start; tracker.Set(4) })
		group.Go(func() { <-start; tracker.Finish(failure, "sample", "overlap") })
		close(start)
		group.Wait()
		tracker.Finish(failure, "sample", "settled")

		counts := map[string]int{}
		for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte{'\n'}) {
			var record struct {
				Sample string
				Done   *int
			}
			if err := json.Unmarshal(line, &record); err != nil {
				t.Fatal(err)
			}
			if record.Sample != "" {
				if _, exists := counts[record.Sample]; exists {
					t.Fatalf("duplicate %s observation", record.Sample)
				}
				if record.Done == nil {
					t.Fatalf("missing count for %s observation", record.Sample)
				}
				counts[record.Sample] = *record.Done
			}
		}
		// Add then Set passes through 0, 1, 4. Set then Add passes
		// through 0, 4, 5. Handler delivery order does not affect the count.
		overlap, sampled := counts["overlap"]
		settled := counts["settled"]
		if !sampled || !(settled == 4 && slices.Contains([]int{0, 1, 4}, overlap) ||
			settled == 5 && slices.Contains([]int{0, 4, 5}, overlap)) {
			t.Fatalf("inconsistent progress observations: %v", counts)
		}
	}
}

func TestCompletionClampsToRange(t *testing.T) {
	if got := Completion(-1, 4); got != "0.0%" {
		t.Fatalf("low clamp = %s", got)
	}
	if got := Completion(5, 4); got != "100.0%" {
		t.Fatalf("high clamp = %s", got)
	}
	if got := Completion(1, 0); got != "" {
		t.Fatalf("unknown total = %q", got)
	}
}

func testLogger(out *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return attr
		},
	}))
}

func TestTrackerAddSaturatesWithoutOverflow(t *testing.T) {
	for _, total := range []int64{0, 10, math.MaxInt64} {
		tracker := New(slog.New(slog.DiscardHandler), Options{Total: total})
		for _, start := range []int64{0, 1, 9, math.MaxInt64 - 1, math.MaxInt64} {
			for _, delta := range []int64{math.MinInt64, -1, 0, 1, 2, math.MaxInt64} {
				tracker.Set(start)
				before := tracker.current()
				tracker.Add(delta)
				// Compute the expected value without fixed-width addition.
				sum := new(big.Int).Add(big.NewInt(before), big.NewInt(delta))
				limit := int64(math.MaxInt64)
				if total > 0 {
					limit = total
				}
				want := int64(0)
				if sum.Cmp(big.NewInt(limit)) > 0 {
					want = limit
				} else if sum.Sign() > 0 {
					want = sum.Int64()
				}
				if got := tracker.current(); got != want {
					t.Fatalf("total %d, %d + %d: got %d, want %d", total, before, delta, got, want)
				}
			}
		}
	}
}

func TestFinishPreservesCallerAttributeStorage(t *testing.T) {
	var out bytes.Buffer
	tracker := New(testLogger(&out), Options{Name: "import"})
	attrs := []any{"phase", "read", "batch", 3}
	want := slices.Clone(attrs)
	tracker.Finish(errors.New("stopped"), attrs[:2]...)
	if !slices.Equal(attrs, want) {
		t.Fatalf("caller attributes changed to %v", attrs)
	}
	if line := out.String(); !strings.Contains(line, "phase=read") || !strings.Contains(line, "err=stopped") {
		t.Fatalf("missing final attributes in %s", line)
	}
}
