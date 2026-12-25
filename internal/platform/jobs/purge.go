package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// PurgeBatchSize is the most rows one purge statement deletes. A large backlog is deleted in batches, each committed on
// its own, so no statement runs into the statement timeout and progress is kept if the job's timeout stops it.
const PurgeBatchSize = 1000

// PurgeInBatches calls deleteBatch, which deletes up to PurgeBatchSize rows and returns how many it deleted, until a
// call deletes fewer than a batch. It returns the total deleted, including the batches before an error.
func PurgeInBatches(
	ctx context.Context, deleteBatch func(ctx context.Context, batchSize int32) (int64, error),
) (int64, error) {
	var total int64
	for {
		n, err := deleteBatch(ctx, PurgeBatchSize)
		total += n
		if err != nil || n < PurgeBatchSize {
			return total, err
		}
	}
}

// PurgeKind is the recurring job that deletes dead and orphaned jobs.
var PurgeKind = Kind{Name: "jobs.purge_dead"}

// PurgeJobHandler hourly deletes jobs untouched for the retention period (JOBS_RETENTION) that are dead, or of a
// kind no handler here runs: a schedule removed from code, or an enqueued kind no version handles any more. The wait
// keeps a rolling deploy or a rollback from losing jobs the other version still runs.
type PurgeJobHandler struct {
	pool      db.DBTX
	repo      jobRepository
	retention time.Duration
	kinds     func() []string
	logger    *slog.Logger
}

// NewPurgeJobHandler returns the purge handler. kinds is read at each run, since the worker that knows them also
// runs it.
func NewPurgeJobHandler(
	pool db.DBTX, retention time.Duration, kinds func() []string, logger *slog.Logger,
) *PurgeJobHandler {
	return &PurgeJobHandler{pool: pool, retention: retention, kinds: kinds, logger: logger}
}

// Kind implements Handler.
func (p *PurgeJobHandler) Kind() Kind { return PurgeKind }

// Interval implements Handler.
func (p *PurgeJobHandler) Interval() time.Duration { return time.Hour }

// Handle implements Handler.
func (p *PurgeJobHandler) Handle(ctx context.Context, _ json.RawMessage) error {
	kinds := p.kinds()
	n, err := PurgeInBatches(ctx, func(ctx context.Context, batchSize int32) (int64, error) {
		return p.repo.purge(ctx, p.pool, kinds, p.retention, batchSize)
	})
	if n > 0 {
		p.logger.InfoContext(ctx, "purged dead or orphaned jobs", slog.Int64("count", n))
	}
	if err != nil {
		return fmt.Errorf("purge jobs: %w", err)
	}
	return nil
}
