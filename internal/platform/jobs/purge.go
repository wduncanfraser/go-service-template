package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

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
	n, err := p.repo.purge(ctx, p.pool, p.kinds(), p.retention)
	if err != nil {
		return fmt.Errorf("purge jobs: %w", err)
	}
	if n > 0 {
		p.logger.InfoContext(ctx, "purged dead or orphaned jobs", slog.Int64("count", n))
	}
	return nil
}
