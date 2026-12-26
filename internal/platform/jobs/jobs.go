// Package jobs is a Postgres job queue: jobs are rows in the job table, enqueued in the caller's transaction and
// run by workers in the service after commit.
//
// A job runs at least once: a worker that stops mid-run leaves it to be reclaimed once its lease passes, so
// handlers must be idempotent. A failed job is retried with backoff until max_attempts, then kept as dead. A
// recurring job has one row, rescheduled after each run, so it runs once across all replicas.
package jobs

import (
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"

	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

const (
	// DefaultMaxAttempts is how many times a job is run before it's left dead, unless its Kind says otherwise.
	DefaultMaxAttempts = 20
	// DefaultTimeout is how long a handler may run, unless its Kind says otherwise.
	DefaultTimeout = 4 * time.Minute

	// leaseMargin is how much longer a claimed job's lease is than the longest handler timeout, so a job is never
	// run twice at once: a run times out before another worker can reclaim it.
	leaseMargin        = time.Minute
	maxBackoff         = time.Hour
	maxBackoffExponent = 12 // 2^12 s is past maxBackoff
	minJitter          = 0.5
)

// Kind is a kind of job, and how its jobs run: each is tried at most MaxAttempts times (stored in the job's row at
// enqueue), each run for at most Timeout. Zero values take DefaultMaxAttempts and DefaultTimeout. Give a kind more
// attempts when it must outlast a longer outage: with the one-hour backoff cap, 20 attempts span about 5–9 hours.
type Kind struct {
	// Name identifies the kind, e.g. authorization.delete_tuples. It's stored in each job's row.
	Name        string
	MaxAttempts int
	Timeout     time.Duration
}

func (k Kind) maxAttempts() int32 {
	if k.MaxAttempts <= 0 {
		return DefaultMaxAttempts
	}
	return int32(min(k.MaxAttempts, math.MaxInt32))
}

func (k Kind) timeout() time.Duration {
	if k.Timeout <= 0 {
		return DefaultTimeout
	}
	return k.Timeout
}

// Handler runs one kind of job. Handle must be idempotent: a job can run more than once.
type Handler interface {
	// Kind is the job kind this handles.
	Kind() Kind
	// Interval is how often a recurring kind runs, or 0 for a kind that's enqueued. A recurring kind has one
	// row, created at startup, which a worker reschedules after each run, failed or not. Its claims aren't
	// counted as attempts, so it never dies, even after runs that were never recorded.
	Interval() time.Duration
	// Handle runs the job. An error retries it later.
	Handle(ctx context.Context, payload json.RawMessage) error
}

// claimedJob is a job a worker has claimed. lockedUntil is its lease, and also identifies this claim: a worker that
// finishes after its lease passed, and another worker reclaimed the job, can't then delete or reschedule it.
type claimedJob struct {
	id          uuid.UUID
	kind        string
	payload     []byte
	attempts    int32
	maxAttempts int32
	lockedUntil *time.Time
}

// kindStats is the queue's state for one kind: due jobs waiting for a worker, dead jobs, and lagSeconds, how long
// the oldest due job has waited past its run_at (0 when none is due).
type kindStats struct {
	kind       string
	due        int64
	dead       int64
	lagSeconds float64
}

// Enqueue adds a job of kind with payload (marshaled to JSON). Pass the caller's transaction: the job then
// exists only if that transaction commits.
func Enqueue(ctx context.Context, q db.DBTX, kind Kind, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return repository.Opaque("marshal "+kind.Name+" payload", err)
	}
	if err := (jobRepository{}).enqueue(ctx, q, kind, data); err != nil {
		return repository.Opaque("enqueue "+kind.Name, err)
	}
	return nil
}

// Backoff is the delay before retrying a job that has failed attempts times: 2^attempts seconds, at most an
// hour, scaled by a random 50–100% so jobs that failed together don't retry together. random returns a value in
// [0, 1); nil uses math/rand.
func Backoff(attempts int, random func() float64) time.Duration {
	if random == nil {
		random = rand.Float64
	}
	exponent := min(max(attempts, 0), maxBackoffExponent)
	exponential := min(time.Duration(math.Pow(2, float64(exponent)))*time.Second, maxBackoff)
	return time.Duration(float64(exponential) * (minJitter + random()*(1-minJitter)))
}
