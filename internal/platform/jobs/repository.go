package jobs

import (
	"context"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// jobRepository runs the job table's queries, for this package only: services enqueue through Enqueue. Every method
// takes the db.DBTX to run on. Times are the database's (now()), so replicas with skewed clocks agree on what's due
// and whose lease has passed.
type jobRepository struct{}

// enqueue inserts a job of kind with payload (JSON) on q.
func (jobRepository) enqueue(ctx context.Context, q db.DBTX, kind Kind, payload []byte) error {
	return repository.Wrap(db.New(q).EnqueueJob(ctx, db.EnqueueJobParams{
		Kind: kind.Name, Payload: payload, MaxAttempts: kind.maxAttempts(),
	}))
}

// register creates the row of a recurring kind, due now, unless it exists.
func (jobRepository) register(ctx context.Context, q db.DBTX, kind Kind) error {
	return repository.Wrap(db.New(q).RegisterRecurringJob(ctx, db.RegisterRecurringJobParams{
		Kind: kind.Name, MaxAttempts: kind.maxAttempts(),
	}))
}

// claim leases up to limit due jobs of kinds for lease. Rows another worker is claiming are skipped, not waited for.
func (jobRepository) claim(
	ctx context.Context, q db.DBTX, kinds []string, limit int, lease time.Duration,
) ([]claimedJob, error) {
	rows, err := db.New(q).ClaimJobs(ctx, db.ClaimJobsParams{
		LeaseSeconds: lease.Seconds(), Kinds: kinds, MaxJobs: int32(min(limit, 1<<16)), //nolint:gosec // bounded
	})
	if err != nil {
		return nil, repository.Wrap(err)
	}
	jobs := make([]claimedJob, len(rows))
	for i, r := range rows {
		jobs[i] = claimedJob{
			id: r.ID, kind: r.Kind, payload: r.Payload,
			attempts: r.Attempts, maxAttempts: r.MaxAttempts, lockedUntil: r.LockedUntil,
		}
	}
	return jobs, nil
}

// delete deletes a job that succeeded, unless another worker has since reclaimed it.
func (jobRepository) delete(ctx context.Context, q db.DBTX, job claimedJob) error {
	return repository.Wrap(db.New(q).DeleteJob(ctx, db.DeleteJobParams{ID: job.id, LockedUntil: job.lockedUntil}))
}

// reschedule makes a job due again after delay, recording lastError (nil clears it), unless another worker has since
// reclaimed it. resetAttempts is for a recurring job, which starts each run afresh.
func (jobRepository) reschedule(
	ctx context.Context, q db.DBTX, job claimedJob, delay time.Duration, lastError *string, resetAttempts bool,
) error {
	return repository.Wrap(db.New(q).RescheduleJob(ctx, db.RescheduleJobParams{
		DelaySeconds:  delay.Seconds(),
		LastError:     lastError,
		ResetAttempts: resetAttempts,
		ID:            job.id,
		LockedUntil:   job.lockedUntil,
	}))
}

// stats is the queue's state per kind that has rows: one grouped scan of the table.
func (jobRepository) stats(ctx context.Context, q db.DBTX) ([]kindStats, error) {
	rows, err := db.New(q).JobStats(ctx)
	if err != nil {
		return nil, repository.Wrap(err)
	}
	stats := make([]kindStats, len(rows))
	for i, r := range rows {
		stats[i] = kindStats{kind: r.Kind, due: r.Due, dead: r.Dead, lagSeconds: r.LagSeconds}
	}
	return stats, nil
}

// purge deletes up to batchSize of the jobs untouched for olderThan that are dead, or whose kind isn't one of
// registeredKinds.
//
// Returns the number deleted.
func (jobRepository) purge(
	ctx context.Context, q db.DBTX, registeredKinds []string, olderThan time.Duration, batchSize int32,
) (int64, error) {
	n, err := db.New(q).PurgeJobs(ctx, db.PurgeJobsParams{
		OlderThanSeconds: olderThan.Seconds(), RegisteredKinds: registeredKinds, BatchSize: batchSize,
	})
	return n, repository.Wrap(err)
}
