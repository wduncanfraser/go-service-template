package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

// queueSampleInterval is how often Run samples the queue into the gauges.
const queueSampleInterval = 15 * time.Second

// Worker runs due jobs with the handlers for their kinds.
//
// While it runs, it samples the queue every 15 seconds into gauges per kind: jobs.due (due and unclaimed),
// jobs.dead, and jobs.lag (seconds the oldest due job has waited past its run_at). The queue is shared, so every
// replica running workers reports the same values: aggregate with max, not sum.
type Worker struct {
	pool       db.DBTX
	repo       jobRepository
	handlers   map[string]Handler
	kinds      []string
	workers    int
	poll       time.Duration
	lease      time.Duration
	tracer     trace.Tracer
	runs       metric.Int64Counter
	logger     *slog.Logger
	registered atomic.Bool

	statsMu sync.Mutex
	stats   []kindStats
}

// NewWorker builds a worker that runs cfg.Workers jobs at once (see Run) with handlers, one per kind.
//
// A claim leases a job for the longest handler timeout plus a minute; a job whose worker stopped is reclaimed once
// that passes.
func NewWorker(
	pool db.DBTX, cfg config.Jobs, tel *telemetry.Telemetry, logger *slog.Logger, handlers ...Handler,
) (*Worker, error) {
	runs, err := tel.MeterProvider.Meter(telemetry.InstrumentationScope).Int64Counter("jobs.runs",
		metric.WithDescription("Job runs, by kind and outcome (success, retry or dead)."))
	if err != nil {
		return nil, fmt.Errorf("create jobs.runs counter: %w", err)
	}
	w := &Worker{
		pool:     pool,
		handlers: make(map[string]Handler, len(handlers)),
		workers:  cfg.Workers,
		poll:     cfg.PollInterval,
		lease:    DefaultTimeout,
		tracer:   tel.Tracer(),
		runs:     runs,
		logger:   logger,
	}
	for _, h := range handlers {
		w.handlers[h.Kind().Name] = h
		w.kinds = append(w.kinds, h.Kind().Name)
		w.lease = max(w.lease, h.Kind().timeout())
	}
	w.lease += leaseMargin
	if err := w.registerGauges(tel); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Worker) registerGauges(tel *telemetry.Telemetry) error {
	meter := tel.MeterProvider.Meter(telemetry.InstrumentationScope)
	due, err := meter.Int64ObservableGauge("jobs.due",
		metric.WithDescription("Jobs due and waiting for a worker, by kind."))
	if err != nil {
		return fmt.Errorf("create jobs.due gauge: %w", err)
	}
	dead, err := meter.Int64ObservableGauge("jobs.dead",
		metric.WithDescription("Dead jobs, kept for inspection, by kind."))
	if err != nil {
		return fmt.Errorf("create jobs.dead gauge: %w", err)
	}
	lag, err := meter.Float64ObservableGauge("jobs.lag", metric.WithUnit("s"),
		metric.WithDescription("How long the oldest due job of each kind has waited past its run_at."))
	if err != nil {
		return fmt.Errorf("create jobs.lag gauge: %w", err)
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		w.statsMu.Lock()
		defer w.statsMu.Unlock()
		for _, s := range w.stats {
			kind := metric.WithAttributes(attribute.String("kind", s.kind))
			o.ObserveInt64(due, s.due, kind)
			o.ObserveInt64(dead, s.dead, kind)
			o.ObserveFloat64(lag, s.lagSeconds, kind)
		}
		return nil
	}, due, dead, lag)
	if err != nil {
		return fmt.Errorf("register job gauges: %w", err)
	}
	return nil
}

// SampleQueue samples the queue into the jobs.due, jobs.dead and jobs.lag gauges. Kinds this worker runs report 0
// when they have no rows, so their series always exist. A failed sample keeps the previous values.
func (w *Worker) SampleQueue(ctx context.Context) {
	sampled, err := w.repo.stats(ctx, w.pool)
	if err != nil {
		w.logger.WarnContext(ctx, "couldn't sample the job queue", slog.Any("error", err))
		return
	}
	stats := make([]kindStats, 0, len(sampled)+len(w.kinds))
	seen := make(map[string]bool, len(sampled))
	for _, s := range sampled {
		stats = append(stats, s)
		seen[s.kind] = true
	}
	for _, kind := range w.kinds {
		if !seen[kind] {
			stats = append(stats, kindStats{kind: kind})
		}
	}
	w.statsMu.Lock()
	w.stats = stats
	w.statsMu.Unlock()
}

// sampleQueueUntil samples the queue every queueSampleInterval until ctx is cancelled.
func (w *Worker) sampleQueueUntil(ctx context.Context) {
	ticker := time.NewTicker(queueSampleInterval)
	defer ticker.Stop()
	for {
		w.SampleQueue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Kinds returns the kinds this worker runs: the purge job treats any other kind as orphaned.
func (w *Worker) Kinds() []string { return slices.Clone(w.kinds) }

// Run runs the worker's loops until ctx is cancelled, and returns once their current jobs are done. Each loop
// claims and runs one job at a time, and looks again after the poll interval (JOBS_POLL_INTERVAL) when none is
// due. After a failed claim, such as during a database outage, it waits twice as long each time, up to
// maxClaimBackoff, so the outage isn't logged every poll.
//
// Claims run on ctx, so shutdown also ends one in progress, and no job starts after it. Jobs run on jobCtx, which
// ctx's cancellation doesn't reach, so shutdown lets them finish. Cancel jobCtx to stop the ones still running:
// another worker reclaims each once its lease passes.
func (w *Worker) Run(ctx, jobCtx context.Context) {
	var wg sync.WaitGroup
	if w.workers > 0 {
		wg.Go(func() { w.sampleQueueUntil(ctx) })
	}
	for range w.workers {
		wg.Go(func() {
			failures := 0
			for ctx.Err() == nil {
				ran, err := w.claimAndRun(ctx, jobCtx, 1)
				if err != nil {
					failures++
				} else {
					failures = 0
				}
				if ran > 0 {
					continue
				}
				select {
				case <-ctx.Done():
				case <-time.After(claimWait(w.poll, failures)):
				}
			}
		})
	}
	wg.Wait()
}

// maxClaimBackoff is the longest a loop waits after failed claims.
const maxClaimBackoff = 30 * time.Second

// claimWait is how long a loop waits before claiming again: the poll interval, doubled for each failed claim in a
// row after the first, up to maxClaimBackoff (or the poll interval, if that's longer).
func claimWait(poll time.Duration, failures int) time.Duration {
	wait := poll
	for range failures - 1 {
		if wait >= maxClaimBackoff {
			break
		}
		wait *= 2
	}
	return max(min(wait, maxClaimBackoff), poll)
}

// RunDue creates the recurring jobs' rows, if that hasn't succeeded yet, then claims up to limit due jobs and
// runs them concurrently. It returns how many it ran.
//
// It returns only once every claimed job has finished, so one slow job holds back the whole batch. Run's loops
// therefore claim one job at a time: a slow job holds only its own loop. Calling this with a larger limit suits
// tests and one-off runs, not a worker loop.
func (w *Worker) RunDue(ctx context.Context, limit int) int {
	ran, _ := w.claimAndRun(ctx, ctx, limit)
	return ran
}

// claimAndRun is RunDue, claiming on claimCtx and running the jobs on jobCtx, also returning the error if the
// claim failed (it's logged here, unless claimCtx ended it).
func (w *Worker) claimAndRun(claimCtx, jobCtx context.Context, limit int) (int, error) {
	if !w.registered.Load() {
		w.registerSchedules(claimCtx)
	}
	jobs, err := w.repo.claim(claimCtx, w.pool, w.kinds, limit, w.lease)
	if err != nil {
		if claimCtx.Err() == nil {
			w.logger.ErrorContext(claimCtx, "couldn't claim jobs", slog.Any("error", err))
		}
		return 0, err
	}
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(func() { w.run(jobCtx, job) })
	}
	wg.Wait()
	return len(jobs), nil
}

// registerSchedules is retried by each RunDue until it succeeds, so the service may start while Postgres is down.
func (w *Worker) registerSchedules(ctx context.Context) {
	for _, h := range w.handlers {
		if h.Interval() == 0 {
			continue
		}
		if err := w.repo.register(ctx, w.pool, h.Kind()); err != nil {
			w.logger.WarnContext(ctx, "couldn't register the recurring jobs", slog.Any("error", err))
			return
		}
	}
	w.registered.Store(true)
}

func (w *Worker) run(ctx context.Context, job claimedJob) {
	handler := w.handlers[job.kind]
	attrs := []attribute.KeyValue{attribute.String("job.id", job.id.String()), attribute.String("job.kind", job.kind)}
	// A recurring job's claims aren't counted (its attempts stay 0), so it has no attempt number.
	if handler.Interval() == 0 {
		attrs = append(attrs, attribute.Int("job.attempt", int(job.attempts)))
	}
	ctx, span := w.tracer.Start(ctx, "job "+job.kind,
		trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindConsumer), trace.WithAttributes(attrs...))
	defer span.End()

	err := w.attempt(ctx, handler, job)
	if err != nil && ctx.Err() != nil {
		// Stopped at shutdown, not failed: it isn't recorded or counted, and another worker reclaims it once its
		// lease passes.
		w.logger.InfoContext(ctx, "job stopped at shutdown; it runs again after its lease",
			slog.String("job_id", job.id.String()), slog.String("job_kind", job.kind))
		span.SetStatus(codes.Error, "stopped at shutdown")
		return
	}
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)
	}
	w.record(ctx, handler, job, err)
}

func (w *Worker) attempt(ctx context.Context, handler Handler, job claimedJob) (err error) {
	timeout := handler.Kind().timeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			w.logger.ErrorContext(ctx, "panic in job", slog.String("job_id", job.id.String()),
				slog.String("job_kind", job.kind), slog.Any("panic", r), slog.String("stack", string(debug.Stack())))
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	err = handler.Handle(ctx, job.payload)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		err = fmt.Errorf("timed out after %s: %w", timeout, err)
	}
	return err
}

// record deletes, reschedules or retries job after a run that failed with err (nil: succeeded).
func (w *Worker) record(ctx context.Context, handler Handler, job claimedJob, err error) {
	interval := handler.Interval()
	outcome := "success"
	switch {
	case err == nil:
	case interval > 0 || job.attempts < job.maxAttempts:
		outcome = "retry"
	default:
		outcome = "dead"
	}

	var lastError *string
	if err != nil {
		message := err.Error()
		lastError = &message
	}
	var saveErr error
	switch {
	case interval > 0:
		saveErr = w.reschedule(ctx, job, interval, lastError, true)
	case err == nil:
		saveErr = w.repo.delete(ctx, w.pool, job)
	default:
		saveErr = w.reschedule(ctx, job, Backoff(int(job.attempts), nil), lastError, false)
	}
	if saveErr != nil {
		w.logger.ErrorContext(ctx, "couldn't record a job's outcome",
			slog.String("job_id", job.id.String()), slog.Any("error", saveErr))
	}

	w.runs.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", job.kind), attribute.String("outcome", outcome)))
	if err != nil {
		w.logFailure(ctx, job, interval > 0, outcome, err)
	}
}

func (w *Worker) reschedule(
	ctx context.Context, job claimedJob, delay time.Duration, lastError *string, resetAttempts bool,
) error {
	return w.repo.reschedule(ctx, w.pool, job, delay, lastError, resetAttempts)
}

// logFailure logs a failed run. A recurring job has no attempt number: it runs again on its interval, whatever
// happens.
func (w *Worker) logFailure(ctx context.Context, job claimedJob, recurring bool, outcome string, err error) {
	attrs := []any{slog.String("job_id", job.id.String()), slog.String("job_kind", job.kind), slog.Any("error", err)}
	if recurring {
		w.logger.WarnContext(ctx, fmt.Sprintf("recurring job %s failed: %v", job.kind, err), attrs...)
		return
	}
	message := fmt.Sprintf("job %s failed (attempt %d of %d)", job.kind, job.attempts, job.maxAttempts)
	if outcome == "dead" {
		w.logger.ErrorContext(ctx, message+"; giving up", attrs...)
		return
	}
	w.logger.WarnContext(ctx, message, attrs...)
}
