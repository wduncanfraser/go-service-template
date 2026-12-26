//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

var (
	flakyKind     = jobs.Kind{Name: "test.flaky"}
	recurringKind = jobs.Kind{Name: "test.recurring"}
	slowKind      = jobs.Kind{Name: "test.slow", Timeout: 100 * time.Millisecond}
)

// flaky fails each job's first `failures` runs (from its payload), then succeeds; it records each payload.
type flaky struct {
	kind     jobs.Kind // flakyKind when unset
	mu       sync.Mutex
	runs     []json.RawMessage
	attempts map[string]int
}

func (f *flaky) Kind() jobs.Kind {
	if f.kind.Name == "" {
		return flakyKind
	}
	return f.kind
}

func (*flaky) Interval() time.Duration { return 0 }

func (f *flaky) Handle(_ context.Context, payload json.RawMessage) error {
	var p struct{ Failures int }
	if err := json.Unmarshal(payload, &p); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, payload)
	if f.attempts == nil {
		f.attempts = map[string]int{}
	}
	f.attempts[string(payload)]++
	if f.attempts[string(payload)] <= p.Failures {
		return errors.New("not yet")
	}
	return nil
}

func (f *flaky) runCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runs)
}

type recurring struct{ runs int }

// slow runs for longer than its kind's timeout.
type slow struct{}

func (slow) Kind() jobs.Kind         { return slowKind }
func (slow) Interval() time.Duration { return 0 }

func (slow) Handle(ctx context.Context, _ json.RawMessage) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		return nil
	}
}

func (*recurring) Kind() jobs.Kind         { return recurringKind }
func (*recurring) Interval() time.Duration { return time.Hour }

func (r *recurring) Handle(context.Context, json.RawMessage) error {
	r.runs++
	return nil
}

func newWorker(t *testing.T, workers int, handlers ...jobs.Handler) *jobs.Worker {
	t.Helper()
	tel, err := telemetry.NewForTest(nil)
	require.NoError(t, err)
	cfg := config.Jobs{Workers: workers, Retention: 14 * 24 * time.Hour, PollInterval: time.Second}
	w, err := jobs.NewWorker(env.app.Pool, cfg, tel, slog.New(slog.NewTextHandler(io.Discard, nil)), handlers...)
	require.NoError(t, err)
	return w
}

func enqueueFlaky(t *testing.T, failures, n int) {
	t.Helper()
	enqueue(t, flakyKind, failures, n)
}

func enqueue(t *testing.T, kind jobs.Kind, failures, n int) {
	t.Helper()
	payload := map[string]int{"failures": failures, "n": n}
	require.NoError(t, jobs.Enqueue(t.Context(), env.app.Pool, kind, payload))
}

func execSQL(t *testing.T, sql string) {
	t.Helper()
	_, err := env.app.Pool.Exec(t.Context(), sql)
	require.NoError(t, err)
}

func makeDue(t *testing.T) { execSQL(t, "UPDATE job SET run_at = now()") }

// TestJobWorkers covers how workers claim and run jobs.
func TestJobWorkers(t *testing.T) {
	t.Run("started workers run enqueued jobs until stopped", func(t *testing.T) {
		resetDB(t)
		handler := &flaky{}
		worker := newWorker(t, 2, handler)
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			worker.Run(ctx, context.WithoutCancel(ctx))
			close(done)
		}()

		for n := range 3 {
			enqueueFlaky(t, 0, n)
		}
		assert.Eventually(t, func() bool { return jobCount(t, flakyKind) == 0 }, 5*time.Second, 50*time.Millisecond)

		stop()
		<-done
		assert.Equal(t, 3, handler.runCount())
	})

	t.Run("a claim in progress when shutdown starts runs no job", func(t *testing.T) {
		resetDB(t)
		handler := &flaky{}
		worker := newWorker(t, 1, handler)
		enqueueFlaky(t, 0, 0)
		// Holds the worker's claim until the test releases the table.
		lock, err := env.app.Pool.Begin(t.Context())
		require.NoError(t, err)
		defer func() { _ = lock.Rollback(context.Background()) }()
		_, err = lock.Exec(t.Context(), "LOCK TABLE job IN ACCESS EXCLUSIVE MODE")
		require.NoError(t, err)

		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			worker.Run(ctx, context.WithoutCancel(ctx))
			close(done)
		}()
		time.Sleep(300 * time.Millisecond) // the claim is waiting for the lock
		stop()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the worker kept waiting on its claim after shutdown started")
		}
		require.NoError(t, lock.Rollback(t.Context()))
		assert.Zero(t, handler.runCount())
		assert.Equal(t, 1, jobCount(t, flakyKind))
	})

	t.Run("concurrent workers never claim the same job", func(t *testing.T) {
		resetDB(t)
		handler := &flaky{}
		first, second := newWorker(t, 0, handler), newWorker(t, 0, handler)
		for n := range 20 {
			enqueueFlaky(t, 0, n)
		}

		var wg sync.WaitGroup
		var ran [2]int
		for i, w := range []*jobs.Worker{first, second} {
			wg.Go(func() { ran[i] = w.RunDue(t.Context(), 20) })
		}
		wg.Wait()

		assert.Equal(t, 20, ran[0]+ran[1])
		seen := map[string]bool{}
		for _, payload := range handler.runs {
			assert.False(t, seen[string(payload)], "ran twice: %s", payload)
			seen[string(payload)] = true
		}
		assert.Len(t, seen, 20)
		assert.Zero(t, jobCount(t, flakyKind))
	})

	t.Run("a job is reclaimed once its lease passes", func(t *testing.T) {
		resetDB(t)
		handler := &flaky{}
		worker := newWorker(t, 0, handler)
		enqueueFlaky(t, 0, 0)
		execSQL(t, "UPDATE job SET locked_until = now() + interval '1 minute'")

		assert.Equal(t, 0, worker.RunDue(t.Context(), 10))

		execSQL(t, "UPDATE job SET locked_until = now() - interval '1 second'")
		assert.Equal(t, 1, worker.RunDue(t.Context(), 10))
		assert.Equal(t, 1, handler.runCount())
		assert.Zero(t, jobCount(t, flakyKind))
	})
}

// TestJobRetries covers failed runs.
func TestJobRetries(t *testing.T) {
	t.Run("a failed job is retried later and deleted once it succeeds", func(t *testing.T) {
		resetDB(t)
		worker := newWorker(t, 0, &flaky{})
		enqueueFlaky(t, 1, 0)

		assert.Equal(t, 1, worker.RunDue(t.Context(), 10))
		var attempts int
		var lastError *string
		var leased bool
		require.NoError(t, env.app.Pool.QueryRow(t.Context(),
			"SELECT attempts, last_error, locked_until IS NOT NULL FROM job").Scan(&attempts, &lastError, &leased))
		assert.Equal(t, 1, attempts)
		require.NotNil(t, lastError)
		assert.Equal(t, "not yet", *lastError)
		assert.False(t, leased)
		assert.Equal(t, 0, worker.RunDue(t.Context(), 10), "not due until its backoff passes")

		makeDue(t)
		assert.Equal(t, 1, worker.RunDue(t.Context(), 10))
		assert.Zero(t, jobCount(t, flakyKind))
	})

	t.Run("a job that fails its kind's max attempts times is dead", func(t *testing.T) {
		resetDB(t)
		kind := jobs.Kind{Name: flakyKind.Name, MaxAttempts: 2}
		worker := newWorker(t, 0, &flaky{kind: kind})
		enqueue(t, kind, 1_000_000, 0)
		var maxAttempts int
		require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT max_attempts FROM job").Scan(&maxAttempts))
		assert.Equal(t, 2, maxAttempts, "set from the kind at enqueue")

		assert.Equal(t, 1, worker.RunDue(t.Context(), 10))
		makeDue(t)
		assert.Equal(t, 1, worker.RunDue(t.Context(), 10))
		makeDue(t)
		assert.Equal(t, 0, worker.RunDue(t.Context(), 10), "dead: never claimed again")

		var attempts int
		require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT attempts FROM job").Scan(&attempts))
		assert.Equal(t, 2, attempts, "kept for inspection")
	})

	t.Run("a run that outlasts its kind's timeout fails and is retried", func(t *testing.T) {
		resetDB(t)
		worker := newWorker(t, 0, slow{})
		require.NoError(t, jobs.Enqueue(t.Context(), env.app.Pool, slowKind, struct{}{}))

		assert.Equal(t, 1, worker.RunDue(t.Context(), 10))
		var attempts int
		var lastError string
		require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT attempts, last_error FROM job").
			Scan(&attempts, &lastError))
		assert.Equal(t, 1, attempts)
		assert.Contains(t, lastError, "timed out after 100ms")
	})
}

func TestRecurringJobs(t *testing.T) {
	t.Run("has one row, rescheduled after each run", func(t *testing.T) {
		resetDB(t)
		handler := &recurring{}

		assert.Equal(t, 1, newWorker(t, 0, handler).RunDue(t.Context(), 10))
		assert.Equal(t, 0, newWorker(t, 0, handler).RunDue(t.Context(), 10),
			"registering again changes nothing, and it isn't due")

		assert.Equal(t, 1, handler.runs)
		var uniqueKey string
		var attempts int
		var leased, later bool
		require.NoError(t, env.app.Pool.QueryRow(t.Context(),
			"SELECT unique_key, attempts, locked_until IS NOT NULL, run_at > now() FROM job").
			Scan(&uniqueKey, &attempts, &leased, &later))
		assert.Equal(t, recurringKind.Name, uniqueKey)
		assert.Zero(t, attempts)
		assert.False(t, leased)
		assert.True(t, later)
	})

	t.Run("never dies from runs that were never recorded", func(t *testing.T) {
		resetDB(t)
		handler := &recurring{}
		newWorker(t, 0, handler).RunDue(t.Context(), 10)

		// A replica that stops mid-run leaves the row leased, and records nothing; another claims it once the lease
		// passes. More such runs than the kind's max attempts.
		q := db.New(env.app.Pool)
		for range 25 {
			execSQL(t, "UPDATE job SET run_at = now(), locked_until = now() - interval '1 second'")
			claimed, err := q.ClaimJobs(t.Context(),
				db.ClaimJobsParams{LeaseSeconds: 60, Kinds: []string{recurringKind.Name}, MaxJobs: 10})
			require.NoError(t, err)
			require.Len(t, claimed, 1)
		}
		execSQL(t, "UPDATE job SET run_at = now(), locked_until = now() - interval '1 second'")

		assert.Equal(t, 1, newWorker(t, 0, handler).RunDue(t.Context(), 10), "still claimable")
		var attempts int
		require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT attempts FROM job").Scan(&attempts))
		assert.Zero(t, attempts)
	})
}

func TestJobQueueSampling(t *testing.T) {
	resetDB(t)
	insert := func(kind, runAt string, attempts int, lockedUntil string) {
		_, err := env.app.Pool.Exec(t.Context(),
			"INSERT INTO job (kind, run_at, attempts, locked_until) VALUES ($1, "+runAt+", $2, "+lockedUntil+")",
			kind, attempts)
		require.NoError(t, err)
	}
	insert(flakyKind.Name, "now() - interval '10 minutes'", 0, "NULL")                    // due, and the oldest
	insert(flakyKind.Name, "now() - interval '1 minute'", 0, "NULL")                      // due
	insert(flakyKind.Name, "now() + interval '1 hour'", 0, "NULL")                        // not due yet
	insert(flakyKind.Name, "now() - interval '1 hour'", 0, "now() + interval '1 minute'") // running
	insert(flakyKind.Name, "now() - interval '1 day'", 20, "NULL")                        // dead
	insert("test.removed", "now()", 20, "NULL")                                           // dead, of a kind no handler runs

	tel, err := telemetry.NewForTest(nil)
	require.NoError(t, err)
	cfg := config.Jobs{Workers: 0, Retention: 14 * 24 * time.Hour, PollInterval: time.Second}
	worker, err := jobs.NewWorker(env.app.Pool, cfg, tel, slog.New(slog.NewTextHandler(io.Discard, nil)),
		&flaky{}, &recurring{})
	require.NoError(t, err)
	worker.SampleQueue(t.Context())

	recorder := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	value := func(name, kind string) float64 {
		t.Helper()
		for line := range strings.Lines(recorder.Body.String()) {
			if strings.HasPrefix(line, name+"{") && strings.Contains(line, `kind="`+kind+`"`) {
				fields := strings.Fields(line)
				v, err := strconv.ParseFloat(fields[len(fields)-1], 64)
				require.NoError(t, err)
				return v
			}
		}
		t.Fatalf("no %s for %s in:\n%s", name, kind, recorder.Body.String())
		return 0
	}
	assert.InDelta(t, 2, value("jobs_due", flakyKind.Name), 0)
	assert.InDelta(t, 1, value("jobs_dead", flakyKind.Name), 0)
	assert.InDelta(t, 630, value("jobs_lag_seconds", flakyKind.Name), 30)
	assert.InDelta(t, 1, value("jobs_dead", "test.removed"), 0)
	assert.InDelta(t, 0, value("jobs_due", recurringKind.Name), 0)
	assert.InDelta(t, 0, value("jobs_lag_seconds", recurringKind.Name), 0)
}

func TestJobPurge(t *testing.T) {
	t.Run("deletes only dead and orphaned jobs past retention", func(t *testing.T) {
		resetDB(t)
		insert := func(kind string, dead, stale bool) {
			attempts := 0
			if dead {
				attempts = 20
			}
			updatedAt := "now()"
			if stale {
				updatedAt = "now() - interval '2 days'"
			}
			label, err := json.Marshal(map[string]any{"label": kind, "dead": dead, "stale": stale})
			require.NoError(t, err)
			_, err = env.app.Pool.Exec(t.Context(),
				"INSERT INTO job (kind, payload, attempts, updated_at) VALUES ($1, $2, $3, "+updatedAt+")",
				kind, label, attempts)
			require.NoError(t, err)
		}
		insert(flakyKind.Name, true, true) // purged
		insert(flakyKind.Name, true, false)
		insert("test.removed", false, true) // purged: no handler runs it
		insert("test.removed", false, false)
		insert(flakyKind.Name, false, true) // live, and its kind is registered

		worker := newWorker(t, 0, &flaky{})
		purge := jobs.NewPurgeJobHandler(env.app.Pool, 24*time.Hour, worker.Kinds, slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, purge.Handle(t.Context(), nil))

		rows, err := env.app.Pool.Query(t.Context(),
			"SELECT kind, attempts >= max_attempts, updated_at < now() - interval '1 day' FROM job ORDER BY kind")
		require.NoError(t, err)
		type row struct {
			kind        string
			dead, stale bool
		}
		var left []row
		for rows.Next() {
			var r row
			require.NoError(t, rows.Scan(&r.kind, &r.dead, &r.stale))
			left = append(left, r)
		}
		require.NoError(t, rows.Err())
		assert.ElementsMatch(t, []row{
			{flakyKind.Name, true, false},
			{"test.removed", false, false},
			{flakyKind.Name, false, true},
		}, left)
	})

	t.Run("deletes a backlog larger than one batch", func(t *testing.T) {
		resetDB(t)
		backlog := 2*jobs.PurgeBatchSize + 500
		_, err := env.app.Pool.Exec(t.Context(),
			`INSERT INTO job (kind, payload, attempts, updated_at)
			 SELECT $1, '{}', 20, now() - interval '2 days' FROM generate_series(1, $2)`,
			flakyKind.Name, backlog)
		require.NoError(t, err)
		_, err = env.app.Pool.Exec(t.Context(),
			"INSERT INTO job (kind, payload, attempts) SELECT $1, '{}', 20 FROM generate_series(1, 3)", flakyKind.Name)
		require.NoError(t, err)

		worker := newWorker(t, 0, &flaky{})
		purge := jobs.NewPurgeJobHandler(env.app.Pool, 24*time.Hour, worker.Kinds, slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, purge.Handle(t.Context(), nil))

		assert.Equal(t, 3, rowCount(t, "job"), "only the dead jobs still inside the retention period are left")
	})

	t.Run("keeps a dead job re-armed while it runs", func(t *testing.T) {
		resetDB(t)
		execSQL(t, "INSERT INTO job (kind, payload, attempts, updated_at) VALUES ('test.flaky', '{}', 20, now() - interval '2 days')")
		worker := newWorker(t, 0, &flaky{})
		purge := jobs.NewPurgeJobHandler(env.app.Pool, 24*time.Hour, worker.Kinds, slog.New(slog.NewTextHandler(io.Discard, nil)))

		whileBlockedOnALock(t,
			func(tx pgx.Tx) {
				_, err := tx.Exec(t.Context(), "UPDATE job SET attempts = 0, run_at = now(), last_error = NULL")
				require.NoError(t, err)
			},
			func() error { return purge.Handle(t.Context(), nil) })

		var attempts int
		require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT attempts FROM job").Scan(&attempts),
			"the re-armed job is kept")
		assert.Zero(t, attempts)
	})
}

// whileBlockedOnALock runs statement (which must take a row lock that hold's transaction holds) in the background,
// waits until it's blocked on that lock, then commits hold and waits for statement to finish.
func whileBlockedOnALock(t *testing.T, hold func(tx pgx.Tx), statement func() error) {
	t.Helper()
	tx, err := env.app.Pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	hold(tx)

	done := make(chan error, 1)
	go func() { done <- statement() }()
	require.Eventually(t, func() bool {
		var waiting int
		err := env.app.Pool.QueryRow(t.Context(),
			"SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND pid <> pg_backend_pid()").
			Scan(&waiting)
		return err == nil && waiting > 0
	}, 10*time.Second, 10*time.Millisecond, "the statement waits for the lock")
	require.NoError(t, tx.Commit(t.Context()))
	require.NoError(t, <-done)
}
