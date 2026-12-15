package worker

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math"
	_ "modernc.org/sqlite"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type testQueue struct {
	db            *sql.DB
	path          string
	claimError    atomic.Bool
	completeError atomic.Bool
	retryError    atomic.Bool
	releaseError  atomic.Bool
	oversize      atomic.Bool
}

func queueAt(t *testing.T, path string) *testQueue {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`create table if not exists tasks(key text primary key, revision text, payload text, result text default '', state text default 'pending', class text, token text default '', until_ns integer default 0, ready_ns integer default 0, attempts integer default 0)`)
	if err != nil {
		t.Fatal(err)
	}
	return &testQueue{db: db, path: path}
}
func newQueue(t *testing.T) *testQueue { return queueAt(t, filepath.Join(t.TempDir(), "jobs.sqlite")) }
func (q *testQueue) put(t *testing.T, key, rev, payload string, class Class) {
	t.Helper()
	_, e := q.db.Exec(`insert into tasks(key,revision,payload,class)values(?,?,?,?) on conflict(key) do update set revision=excluded.revision,payload=excluded.payload,state='pending',token='',until_ns=0,ready_ns=0,attempts=0,class=excluded.class`, key, rev, payload, string(class))
	if e != nil {
		t.Fatal(e)
	}
}
func (q *testQueue) Claim(ctx context.Context, r ClaimRequest) ([]Job[string], error) {
	if q.claimError.Load() {
		return nil, errors.New("fixture")
	}
	tx, e := q.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, `select key,revision,payload,attempts from tasks where state='pending' and class=? and ready_ns<=? and until_ns<=? order by key limit ?`, string(r.Class), r.Now.UnixNano(), r.Now.UnixNano(), r.Limit)
	if e != nil {
		return nil, e
	}
	var jobs []Job[string]
	for rows.Next() {
		var j Job[string]
		if e = rows.Scan(&j.Key, &j.Revision, &j.Payload, &j.Attempts); e != nil {
			rows.Close()
			return nil, e
		}
		j.Token = rand.Text()
		jobs = append(jobs, j)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	for _, j := range jobs {
		if _, e = tx.ExecContext(ctx, `update tasks set token=?,until_ns=? where key=?`, j.Token, r.LeaseUntil.UnixNano(), j.Key); e != nil {
			return nil, e
		}
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	if q.oversize.Load() && len(jobs) > 0 {
		jobs = append(jobs, jobs[0])
	}
	return jobs, nil
}
func (q *testQueue) mutate(ctx context.Context, j Job[string], now time.Time, set string, args ...any) (bool, error) {
	args = append(args, j.Key, j.Revision, j.Token, now.UnixNano())
	r, e := q.db.ExecContext(ctx, `update tasks set `+set+` where key=? and revision=? and token=? and until_ns>? and state='pending'`, args...)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	return n == 1, e
}
func (q *testQueue) Complete(ctx context.Context, j Job[string], result string, now time.Time) (bool, error) {
	if q.completeError.Load() {
		return false, errors.New("fixture")
	}
	return q.mutate(ctx, j, now, `result=?,state='done',token='',until_ns=0`, result)
}
func (q *testQueue) Retry(ctx context.Context, j Job[string], r Retry) (bool, error) {
	if q.retryError.Load() {
		return false, errors.New("fixture")
	}
	state := "pending"
	if r.Permanent {
		state = "failed"
	}
	inc := 0
	if r.CountAttempt {
		inc = 1
	}
	return q.mutate(ctx, j, r.Now, `state=?,ready_ns=?,attempts=attempts+?,token='',until_ns=0`, state, r.At.UnixNano(), inc)
}
func (q *testQueue) Release(ctx context.Context, j Job[string], now time.Time) (bool, error) {
	if q.releaseError.Load() {
		return false, errors.New("fixture")
	}
	return q.mutate(ctx, j, now, `token='',until_ns=0`)
}
func (q *testQueue) count(state string) int {
	var n int
	_ = q.db.QueryRow(`select count(*) from tasks where state=?`, state).Scan(&n)
	return n
}
func fastOpts() Options {
	return Options{Kind: "documents", Concurrency: 2, BatchSize: 4, BatchWait: time.Millisecond, PollEvery: 2 * time.Millisecond, TaskTimeout: time.Second, StoreTimeout: time.Second, RetryBase: time.Millisecond, RetryMax: 10 * time.Millisecond}
}
func eventually(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("condition timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
func waitForHandler(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("handler did not start")
	}
}
func run(t *testing.T, q *testQueue, h Handler[string, string], opts Options) (*Runner[string, string], context.CancelFunc) {
	t.Helper()
	r, e := New[string, string](q, h, opts)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(3 * time.Second):
			t.Error("worker failed to stop")
		}
	})
	return r, cancel
}
func upper(_ context.Context, jobs []Job[string]) ([]string, error) {
	out := make([]string, len(jobs))
	for i, j := range jobs {
		out[i] = strings.ToUpper(j.Payload)
	}
	return out, nil
}

func TestDurableQueueRevisionDeleteAndReclaim(t *testing.T) {
	q := newQueue(t)
	ctx := context.Background()
	q.put(t, "message", "v1", "old", Fresh)
	now := time.Now()
	req := ClaimRequest{Kind: "documents", Class: Fresh, Limit: 1, Now: now, LeaseUntil: now.Add(time.Second)}
	jobs, e := q.Claim(ctx, req)
	if e != nil || len(jobs) != 1 {
		t.Fatal(jobs, e)
	}
	old := jobs[0]
	if e = ValidateJob(old); e != nil {
		t.Fatal(e)
	}
	q.put(t, "message", "v2", "new", Fresh)
	if ok, e := q.Complete(ctx, old, "STALE", now); ok || e != nil {
		t.Fatal("stale completion", ok, e)
	}
	if ok, e := q.Retry(ctx, old, Retry{Now: now, Permanent: true}); ok || e != nil {
		t.Fatal("stale retry", ok, e)
	}
	if ok, e := q.Release(ctx, old, now); ok || e != nil {
		t.Fatal("stale release", ok, e)
	}
	jobs, e = q.Claim(ctx, req)
	if e != nil || len(jobs) != 1 {
		t.Fatal(jobs, e)
	}
	crashed := jobs[0]
	reopened := queueAt(t, q.path)
	req.Now = now.Add(2 * time.Second)
	req.LeaseUntil = now.Add(3 * time.Second)
	jobs, e = reopened.Claim(ctx, req)
	if e != nil || len(jobs) != 1 || jobs[0].Token == crashed.Token {
		t.Fatal(jobs, e)
	}
	if ok, _ := q.Complete(ctx, crashed, "STALE", req.Now); ok {
		t.Fatal("expired owner committed")
	}
	if ok, e := q.Complete(ctx, jobs[0], "NEW", req.Now); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, _ := q.Complete(ctx, jobs[0], "DUPLICATE", req.Now); ok {
		t.Fatal("duplicate completion")
	}
	q.put(t, "message", "v3", "deleted", Fresh)
	req.Now = time.Now()
	req.LeaseUntil = req.Now.Add(time.Second)
	jobs, e = q.Claim(ctx, req)
	if e != nil || len(jobs) != 1 {
		t.Fatal(jobs, e)
	}
	if _, e = q.db.Exec(`delete from tasks where key='message'`); e != nil {
		t.Fatal(e)
	}
	q.put(t, "message", "v3", "recreated", Fresh)
	if ok, _ := q.Complete(ctx, jobs[0], "DELETED", time.Now()); ok {
		t.Fatal("deleted lease resurrected result")
	}
}
func TestRunBatchesAndGitcrawlHashRevision(t *testing.T) {
	q := newQueue(t)
	for i := 0; i < 20; i++ {
		q.put(t, fmt.Sprint(i), "sha256:gitcrawl-title_original", fmt.Sprint(i), Fresh)
	}
	r, cancel := run(t, q, func(ctx context.Context, j []Job[string]) ([]string, error) {
		if len(j) > 4 {
			t.Error("unbounded batch")
		}
		return upper(ctx, j)
	}, fastOpts())
	// SQLite can publish the final row before Complete returns. Wait for the
	// runner's acknowledgement before cancellation can interrupt that call.
	eventually(t, func() bool {
		return q.count("done") == 20 && r.Status().Completed == 20
	})
	cancel()
	eventually(t, func() bool { return r.Status().State == "stopped" })
	if r.Status().Completed != 20 || r.Status().LastSuccessAt.IsZero() {
		t.Fatal(r.Status())
	}
}
func TestFreshnessWhileCatchupAndSlowWork(t *testing.T) {
	q := newQueue(t)
	for i := 0; i < 100; i++ {
		q.put(t, fmt.Sprintf("old-%03d", i), "1", "old", CatchUp)
	}
	opts := fastOpts()
	opts.BatchSize = 1
	started := make(chan struct{}, 2)
	unblock := make(chan struct{})
	r, _ := run(t, q, func(ctx context.Context, j []Job[string]) ([]string, error) {
		if j[0].Payload == "old" {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-unblock:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return upper(ctx, j)
	}, opts)
	waitForHandler(t, started)
	before := time.Now()
	q.put(t, "fresh", "1", "new", Fresh)
	r.Notify()
	close(unblock)
	eventually(t, func() bool {
		var s string
		_ = q.db.QueryRow(`select state from tasks where key='fresh'`).Scan(&s)
		return s == "done"
	})
	if time.Since(before) > 10*time.Second {
		t.Fatal("fresh input waited behind catch-up")
	}
	eventually(t, func() bool { return q.count("done") > 5 })
}
func TestRetryPauseAndPermanentFailure(t *testing.T) {
	for _, test := range []struct {
		name    string
		failure *Failure
		want    string
	}{{"typed nil", nil, "done"}, {"retry", &Failure{Code: "temporary"}, "done"}, {"pause", &Failure{Code: "throttled", Pause: true, RetryAfter: 30 * time.Millisecond}, "done"}, {"permanent", &Failure{Code: "bad_input", Permanent: true}, "failed"}} {
		t.Run(test.name, func(t *testing.T) {
			q := newQueue(t)
			q.put(t, "a", "1", "a", Fresh)
			var calls atomic.Int32
			var first time.Time
			r, _ := run(t, q, func(ctx context.Context, j []Job[string]) ([]string, error) {
				if calls.Add(1) == 1 {
					first = time.Now()
					return nil, test.failure
				}
				if test.failure != nil && test.failure.Pause && time.Since(first) < test.failure.RetryAfter {
					t.Error("ignored retry-after")
				}
				return upper(ctx, j)
			}, fastOpts())
			eventually(t, func() bool { return q.count(test.want) == 1 })
			if test.want == "failed" {
				eventually(t, func() bool { return r.Status().Failed == 1 })
			} else {
				eventually(t, func() bool { return r.Status().Retried == 1 })
			}
		})
	}
}
func TestHandlerCancellationReleasesClaim(t *testing.T) {
	q := newQueue(t)
	q.put(t, "a", "1", "a", Fresh)
	entered := make(chan struct{})
	r, cancel := run(t, q, func(ctx context.Context, _ []Job[string]) ([]string, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}, fastOpts())
	waitForHandler(t, entered)
	if e := r.Run(context.Background()); e == nil {
		t.Fatal("allowed duplicate runner")
	}
	cancel()
	eventually(t, func() bool { return r.Status().State == "stopped" })
	var token string
	if e := q.db.QueryRow(`select token from tasks where key='a'`).Scan(&token); e != nil {
		t.Fatal(e)
	}
	if token != "" || q.count("pending") != 1 {
		t.Fatal("claim not released")
	}
}
func TestInputEditDuringHandlerDiscardsOldResult(t *testing.T) {
	q := newQueue(t)
	q.put(t, "a", "1", "old", Fresh)
	entered := make(chan struct{})
	proceed := make(chan struct{})
	var once atomic.Bool
	r, _ := run(t, q, func(ctx context.Context, j []Job[string]) ([]string, error) {
		if once.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-proceed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return upper(ctx, j)
	}, fastOpts())
	waitForHandler(t, entered)
	q.put(t, "a", "2", "new", Fresh)
	r.Notify()
	close(proceed)
	eventually(t, func() bool { return q.count("done") == 1 && r.Status().Superseded == 1 })
	var result string
	_ = q.db.QueryRow(`select result from tasks where key='a'`).Scan(&result)
	if result != "NEW" {
		t.Fatal(result)
	}
}
func TestErrorsDoNotKillRunner(t *testing.T) {
	for _, mode := range []string{"claim", "complete", "retry", "release", "oversize", "panic", "count", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			q := newQueue(t)
			q.put(t, "a", "1", "a", Fresh)
			opts := fastOpts()
			opts.BatchSize = 1
			opts.MaxAttempts = 1
			switch mode {
			case "claim":
				q.claimError.Store(true)
			case "complete":
				q.completeError.Store(true)
			case "retry":
				q.retryError.Store(true)
			case "release":
				q.completeError.Store(true)
				q.releaseError.Store(true)
			case "oversize":
				q.oversize.Store(true)
			}
			r, cancel := run(t, q, func(ctx context.Context, j []Job[string]) ([]string, error) {
				switch mode {
				case "panic":
					panic("private body")
				case "count":
					return nil, nil
				case "retry":
					return nil, &Failure{Code: "fixture"}
				case "unknown":
					return nil, errors.New("secret body")
				}
				return upper(ctx, j)
			}, opts)
			eventually(t, func() bool { return r.Status().LastError != "" })
			if strings.Contains(r.Status().LastError, "body") {
				t.Fatal("leaked handler text")
			}
			cancel()
		})
	}
}
func TestOptionsAndBackoff(t *testing.T) {
	q := newQueue(t)
	if _, e := New[string, string](nil, upper, Options{Kind: "x"}); e == nil {
		t.Fatal("nil queue")
	}
	if _, e := New[string, string](q, nil, Options{Kind: "x"}); e == nil {
		t.Fatal("nil handler")
	}
	for _, opts := range []Options{{}, {Kind: "x", Concurrency: -1}, {Kind: "x", LeaseDuration: time.Nanosecond}, {Kind: "x", RetryBase: time.Second, RetryMax: time.Millisecond}} {
		if _, e := New[string, string](q, upper, opts); e == nil {
			t.Fatal(opts)
		}
	}
	r, e := New[string, string](q, upper, Options{Kind: "x"})
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 100; i++ {
		r.Notify()
	}
	if r.backoff(100) != time.Minute {
		t.Fatal("uncapped backoff")
	}
	if e = ValidateJob(Job[string]{}); e == nil {
		t.Fatal("invalid claim")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e = r.Run(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestBackoffSaturatesAtMaximumDuration(t *testing.T) {
	const maximum = time.Duration(1<<63 - 1)
	q := newQueue(t)
	for _, base := range []time.Duration{maximum, maximum/2 + 1} {
		r, err := New[string, string](q, upper, Options{Kind: "documents", RetryBase: base, RetryMax: maximum})
		if err != nil {
			t.Fatal(err)
		}
		for range 16 {
			if delay := r.backoff(1); delay != maximum {
				t.Fatalf("base %s: retry delay = %s, want maximum %s", base, delay, maximum)
			}
		}
	}
}

func TestIndependentTaskKinds(t *testing.T) {
	blocked := newQueue(t)
	blocked.put(t, "message", "revision-2", "text", Fresh)
	available := newQueue(t)
	available.put(t, "issue", "sha256:gitcrawl-content", "title and body", Fresh)
	entered := make(chan struct{})
	_, stop := run(t, blocked, func(ctx context.Context, j []Job[string]) ([]string, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}, fastOpts())
	waitForHandler(t, entered)
	opts := fastOpts()
	opts.Kind = "document_hash"
	other, _ := run(t, available, upper, opts)
	eventually(t, func() bool { return available.count("done") == 1 })
	if other.Status().Kind != "document_hash" {
		t.Fatal(other.Status())
	}
	stop()
}

// This adapter models slow storage without real filesystem timing. The durable
// adapter above separately covers SQLite claims and revision/lease fencing.
type budgetQueue struct {
	leaseUntil         time.Time
	completed, retried int
}

func (q *budgetQueue) Claim(_ context.Context, r ClaimRequest) ([]Job[string], error) {
	q.leaseUntil = r.LeaseUntil
	out := make([]Job[string], r.Limit)
	for i := range out {
		key := fmt.Sprint(i)
		if i == len(out)-1 {
			key = "z"
		}
		out[i] = Job[string]{Key: key, Revision: "1", Token: key + "/token", Payload: "input"}
	}
	return out, nil
}
func (q *budgetQueue) Complete(ctx context.Context, j Job[string], _ string, now time.Time) (bool, error) {
	if j.Key != "z" {
		<-ctx.Done()
		return false, ctx.Err()
	}
	if !now.Before(q.leaseUntil) {
		return false, nil
	}
	q.completed++
	return true, nil
}
func (q *budgetQueue) Retry(ctx context.Context, j Job[string], r Retry) (bool, error) {
	if j.Key != "z" {
		<-ctx.Done()
		return false, ctx.Err()
	}
	if !r.Now.Before(q.leaseUntil) {
		return false, nil
	}
	q.retried++
	return true, nil
}
func (q *budgetQueue) Release(ctx context.Context, _ Job[string], _ time.Time) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func TestLeaseBudgetIncludesSlowFailureCleanup(t *testing.T) {
	for _, failRetry := range []bool{false, true} {
		t.Run(fmt.Sprint(failRetry), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := &budgetQueue{}
				opts := fastOpts()
				opts.BatchSize = 8
				opts.StoreTimeout = 20 * time.Millisecond
				opts.TaskTimeout = 200 * time.Millisecond
				handler := func(ctx context.Context, j []Job[string]) ([]string, error) {
					time.Sleep(150 * time.Millisecond)
					if failRetry {
						return nil, &Failure{Code: "retry"}
					}
					return upper(ctx, j)
				}
				r, err := New[string, string](q, handler, opts)
				if err != nil {
					t.Fatal(err)
				}
				jobs, err := r.claim(context.Background(), Fresh)
				if err != nil || len(jobs) != 8 {
					t.Fatal(jobs, err)
				}
				r.process(context.Background(), jobs)
				if failRetry {
					if q.retried != 1 {
						t.Fatal("late retry lost its lease during earlier cleanup:", r.Status())
					}
				} else if q.completed != 1 {
					t.Fatal("late result lost its lease during earlier cleanup:", r.Status())
				}
			})
		})
	}
}
func TestCancellationCleanupHasOneBatchBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &budgetQueue{}
		opts := fastOpts()
		opts.BatchSize = 8
		opts.StoreTimeout = 20 * time.Millisecond
		r, err := New[string, string](q, upper, opts)
		if err != nil {
			t.Fatal(err)
		}
		jobs, err := r.claim(context.Background(), Fresh)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		start := time.Now()
		r.process(ctx, jobs)
		if elapsed := time.Since(start); elapsed != opts.StoreTimeout {
			t.Fatalf("shutdown cleanup exceeded one budget: %s", elapsed)
		}
		if q.completed != 0 || q.retried != 0 {
			t.Fatal("cancellation changed job outcome")
		}
	})
}

type cancelPersistenceQueue struct {
	budgetQueue
	cancel      context.CancelFunc
	stage       string
	outcome     string
	unavailable bool
	writes      int
	released    []string
	canceledAt  time.Time
}

func (q *cancelPersistenceQueue) Claim(ctx context.Context, req ClaimRequest) ([]Job[string], error) {
	jobs, err := q.budgetQueue.Claim(ctx, req)
	switch q.stage {
	case "oversize":
		jobs = append(jobs, Job[string]{Key: "extra", Revision: "1", Token: "dummy"})
	case "invalid":
		jobs[0].Revision = ""
	}
	return jobs, err
}

func (q *cancelPersistenceQueue) persist(ctx context.Context) (bool, error) {
	q.writes++
	if q.writes > 1 {
		return false, ctx.Err()
	}
	q.canceledAt = time.Now()
	q.cancel()
	switch q.outcome {
	case "accepted":
		return true, nil
	case "superseded":
		return false, nil
	default:
		return false, ctx.Err()
	}
}

func (q *cancelPersistenceQueue) Complete(ctx context.Context, _ Job[string], _ string, _ time.Time) (bool, error) {
	return q.persist(ctx)
}

func (q *cancelPersistenceQueue) Retry(ctx context.Context, _ Job[string], _ Retry) (bool, error) {
	return q.persist(ctx)
}

func (q *cancelPersistenceQueue) Release(ctx context.Context, job Job[string], _ time.Time) (bool, error) {
	q.released = append(q.released, job.Key)
	if q.canceledAt.IsZero() {
		q.canceledAt = time.Now()
		q.cancel()
	}
	if q.unavailable {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return true, nil
}

func TestCancellationDuringPersistenceBoundsRunShutdown(t *testing.T) {
	for _, stage := range []string{"retry", "complete", "oversize", "invalid"} {
		for _, outcome := range []string{"error", "accepted", "superseded"} {
			if (stage == "oversize" || stage == "invalid") && outcome != "error" {
				continue
			}
			for _, unavailable := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/unavailable=%t", stage, outcome, unavailable), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						ctx, cancel := context.WithCancel(context.Background())
						defer cancel()
						q := &cancelPersistenceQueue{cancel: cancel, stage: stage, outcome: outcome, unavailable: unavailable}
						opts := Options{Kind: "documents", Concurrency: 1}
						handler := func(ctx context.Context, jobs []Job[string]) ([]string, error) {
							if stage == "retry" {
								return nil, errors.New("provider unavailable")
							}
							return upper(ctx, jobs)
						}
						r, err := New[string, string](q, handler, opts)
						if err != nil {
							t.Fatal(err)
						}
						if err := r.Run(ctx); err != nil {
							t.Fatal(err)
						}
						wantTime := time.Duration(0)
						wantReleases, wantWrites := r.opts.BatchSize, 1
						if stage == "oversize" {
							wantReleases++
						}
						if stage == "oversize" || stage == "invalid" {
							wantWrites = 0
						} else if outcome != "error" {
							wantReleases--
						}
						if unavailable {
							wantTime = r.opts.StoreTimeout
							wantReleases = 1
						}
						if elapsed := time.Since(q.canceledAt); elapsed != wantTime {
							t.Errorf("shutdown after cancellation took %s; want %s", elapsed, wantTime)
						}
						if q.writes != wantWrites || len(q.released) != wantReleases {
							t.Errorf("writes=%d releases=%d; want %d and %d", q.writes, len(q.released), wantWrites, wantReleases)
						}
						s := r.Status()
						var completed, retried, superseded int64
						if outcome == "accepted" && stage == "complete" {
							completed = 1
						} else if outcome == "accepted" && stage == "retry" {
							retried = 1
						} else if outcome == "superseded" {
							superseded = 1
						}
						if s.State != "stopped" || s.InFlight != 0 || s.Completed != completed || s.Retried != retried || s.Superseded != superseded || s.Failed != 0 {
							t.Fatalf("unexpected final status: %+v", s)
						}
					})
				})
			}
		}
	}
}

type queueScopeKey struct{}

type scopeQueue struct {
	budgetQueue
	cancel  context.CancelFunc
	scopes  []any
	bounded []bool
}

func (q *scopeQueue) Complete(context.Context, Job[string], string, time.Time) (bool, error) {
	return false, errors.New("fixture write failed")
}

func (q *scopeQueue) Release(ctx context.Context, _ Job[string], _ time.Time) (bool, error) {
	q.scopes = append(q.scopes, ctx.Value(queueScopeKey{}))
	_, deadline := ctx.Deadline()
	q.bounded = append(q.bounded, deadline && ctx.Err() == nil)
	q.cancel()
	return true, nil
}

func TestReleasePreservesQueueScopeAcrossCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), queueScopeKey{}, "documents"))
	defer cancel()
	q := &scopeQueue{cancel: cancel}
	opts := fastOpts()
	opts.BatchSize, opts.Concurrency = 2, 1
	r, err := New[string, string](q, upper, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
	// The first release follows a failed completion. It cancels the run, so
	// the remaining claim goes through the shared batch cleanup context.
	if len(q.scopes) != 2 {
		t.Fatalf("got %d releases, want 2", len(q.scopes))
	}
	for i, scope := range q.scopes {
		if scope != "documents" || !q.bounded[i] {
			t.Errorf("release %d: scope %v, live deadline %t", i, scope, q.bounded[i])
		}
	}
}

func TestJoinedTypedNilPreservesLaterFailure(t *testing.T) {
	q := newQueue(t)
	q.put(t, "a", "1", "input", Fresh)
	var empty *Failure
	err := fmt.Errorf("handler: %w", errors.Join(empty, &Failure{Code: "bad_input", Permanent: true}))
	r, _ := run(t, q, func(context.Context, []Job[string]) ([]string, error) { return nil, err }, fastOpts())
	eventually(t, func() bool { return r.Status().Failed == 1 })
	if s := r.Status(); s.Retried != 0 || s.LastError != "bad_input" {
		t.Fatalf("lost joined permanent classification: %+v", s)
	}
}

type slowReleaseQueue struct {
	scopeQueue
	started time.Time
	calls   int
}

func (q *slowReleaseQueue) Release(ctx context.Context, _ Job[string], _ time.Time) (bool, error) {
	q.calls++
	if q.calls == 1 {
		q.started = time.Now()
		q.cancel()
	}
	<-ctx.Done()
	return false, ctx.Err()
}

func TestCancellationInsideFailedClaimReleaseSharesDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &slowReleaseQueue{scopeQueue: scopeQueue{cancel: cancel}}
		opts := fastOpts()
		opts.BatchSize, opts.Concurrency = 2, 1
		r, err := New[string, string](q, upper, opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(q.started); elapsed != opts.StoreTimeout || q.calls != 1 {
			t.Fatalf("cleanup took %s across %d releases, want one %s budget", elapsed, q.calls, opts.StoreTimeout)
		}
	})
}

func TestRetryAttemptThresholdDoesNotOverflow(t *testing.T) {
	for _, attempts := range []int{math.MaxInt - 1, math.MaxInt} {
		q := newQueue(t)
		q.put(t, "a", "1", "input", Fresh)
		if _, err := q.db.Exec("update tasks set attempts=?", attempts); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		jobs, err := q.Claim(t.Context(), ClaimRequest{Class: Fresh, Limit: 1, Now: now, LeaseUntil: now.Add(time.Minute)})
		if err != nil || len(jobs) != 1 {
			t.Fatalf("claim %+v: %v", jobs, err)
		}
		opts := fastOpts()
		opts.MaxAttempts = math.MaxInt
		r, err := New[string, string](q, upper, opts)
		if err != nil {
			t.Fatal(err)
		}
		r.fail(t.Context(), jobs, errors.New("retryable"))
		if s := r.Status(); s.Failed != 1 || s.Retried != 0 || q.count("failed") != 1 {
			t.Errorf("attempts %d: %+v", attempts, s)
		}
		var stored int
		var kind string
		if err := q.db.QueryRow("select attempts,typeof(attempts) from tasks").Scan(&stored, &kind); err != nil || kind != "integer" || stored != math.MaxInt {
			t.Errorf("previous %d: stored %d (%s), error %v", attempts, stored, kind, err)
		}
	}
}
