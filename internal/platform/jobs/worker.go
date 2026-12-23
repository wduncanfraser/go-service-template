package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	queries    *db.Queries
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
	stats   []db.JobQueueStatsRow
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
		queries:  db.New(pool),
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
			kind := metric.WithAttributes(attribute.String("kind", s.Kind))
			o.ObserveInt64(due, s.Due, kind)
			o.ObserveInt64(dead, s.Dead, kind)
			o.ObserveFloat64(lag, s.LagSeconds, kind)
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
	sampled, err := w.queries.JobQueueStats(ctx)
	if err != nil {
		w.logger.WarnContext(ctx, "couldn't sample the job queue", slog.Any("error", err))
		return
	}
	stats := make([]db.JobQueueStatsRow, 0, len(sampled)+len(w.kinds))
	seen := make(map[string]bool, len(sampled))
	for _, s := range sampled {
		stats = append(stats, s)
		seen[s.Kind] = true
	}
	for _, kind := range w.kinds {
		if !seen[kind] {
			stats = append(stats, db.JobQueueStatsRow{Kind: kind})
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
// due. Jobs run on a context that ctx's cancellation doesn't reach, so shutdown lets them finish.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	if w.workers > 0 {
		wg.Go(func() { w.sampleQueueUntil(ctx) })
	}
	for range w.workers {
		wg.Go(func() {
			for ctx.Err() == nil {
				if w.RunDue(context.WithoutCancel(ctx), 1) > 0 {
					continue
				}
				select {
				case <-ctx.Done():
				case <-time.After(w.poll):
				}
			}
		})
	}
	wg.Wait()
}

// RunDue creates the recurring jobs' rows, if that hasn't succeeded yet, then claims up to limit due jobs and
// runs them concurrently. It returns how many it ran.
//
// It returns only once every claimed job has finished, so one slow job holds back the whole batch. Run's loops
// therefore claim one job at a time: a slow job holds only its own loop. Calling this with a larger limit suits
// tests and one-off runs, not a worker loop.
func (w *Worker) RunDue(ctx context.Context, limit int) int {
	if !w.registered.Load() {
		w.registerSchedules(ctx)
	}
	jobs, err := w.queries.ClaimJobs(ctx, db.ClaimJobsParams{
		LeaseSeconds: w.lease.Seconds(), Kinds: w.kinds, MaxJobs: int32(min(limit, 1<<16)), //nolint:gosec // bounded
	})
	if err != nil {
		w.logger.ErrorContext(ctx, "couldn't claim jobs", slog.Any("error", err))
		return 0
	}
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(func() { w.run(ctx, job) })
	}
	wg.Wait()
	return len(jobs)
}

// registerSchedules is retried by each RunDue until it succeeds, so the service may start while Postgres is down.
func (w *Worker) registerSchedules(ctx context.Context) {
	for _, h := range w.handlers {
		if h.Interval() == 0 {
			continue
		}
		params := db.RegisterRecurringJobParams{Kind: h.Kind().Name, MaxAttempts: h.Kind().maxAttempts()}
		if err := w.queries.RegisterRecurringJob(ctx, params); err != nil {
			w.logger.WarnContext(ctx, "couldn't register the recurring jobs", slog.Any("error", err))
			return
		}
	}
	w.registered.Store(true)
}

func (w *Worker) run(ctx context.Context, job db.ClaimJobsRow) {
	handler := w.handlers[job.Kind]
	ctx, span := w.tracer.Start(ctx, "job "+job.Kind,
		trace.WithNewRoot(),
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("job.id", job.ID.String()),
			attribute.String("job.kind", job.Kind),
			attribute.Int("job.attempt", int(job.Attempts)),
		))
	defer span.End()

	err := w.attempt(ctx, handler, job)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)
	}
	w.record(ctx, handler, job, err)
}

func (w *Worker) attempt(ctx context.Context, handler Handler, job db.ClaimJobsRow) (err error) {
	timeout := handler.Kind().timeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	err = handler.Handle(ctx, job.Payload)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		err = fmt.Errorf("timed out after %s: %w", timeout, err)
	}
	return err
}

// record deletes, reschedules or retries job after a run that failed with err (nil: succeeded).
func (w *Worker) record(ctx context.Context, handler Handler, job db.ClaimJobsRow, err error) {
	interval := handler.Interval()
	outcome := "success"
	switch {
	case err == nil:
	case interval > 0 || job.Attempts < job.MaxAttempts:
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
		saveErr = w.queries.DeleteJob(ctx, db.DeleteJobParams{ID: job.ID, LockedUntil: job.LockedUntil})
	default:
		saveErr = w.reschedule(ctx, job, Backoff(int(job.Attempts), nil), lastError, false)
	}
	if saveErr != nil {
		w.logger.ErrorContext(ctx, "couldn't record a job's outcome",
			slog.String("job_id", job.ID.String()), slog.Any("error", saveErr))
	}

	w.runs.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", job.Kind), attribute.String("outcome", outcome)))
	if err != nil {
		w.logFailure(ctx, job, outcome, err)
	}
}

func (w *Worker) reschedule(
	ctx context.Context, job db.ClaimJobsRow, delay time.Duration, lastError *string, resetAttempts bool,
) error {
	return w.queries.RescheduleJob(ctx, db.RescheduleJobParams{
		DelaySeconds:  delay.Seconds(),
		LastError:     lastError,
		ResetAttempts: resetAttempts,
		ID:            job.ID,
		LockedUntil:   job.LockedUntil,
	})
}

func (w *Worker) logFailure(ctx context.Context, job db.ClaimJobsRow, outcome string, err error) {
	message := fmt.Sprintf("job %s failed (attempt %d of %d)", job.Kind, job.Attempts, job.MaxAttempts)
	attrs := []any{slog.String("job_id", job.ID.String()), slog.String("job_kind", job.Kind), slog.Any("error", err)}
	if outcome == "dead" {
		w.logger.ErrorContext(ctx, message+"; giving up", attrs...)
		return
	}
	w.logger.WarnContext(ctx, message, attrs...)
}
