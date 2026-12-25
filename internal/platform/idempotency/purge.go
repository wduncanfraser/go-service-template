package idempotency

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/gen/db"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
)

// PurgeKind is the recurring job that deletes expired idempotency keys.
var PurgeKind = jobs.Kind{Name: "idempotency.purge_expired"}

// PurgeJobHandler hourly deletes idempotency keys older than the TTL (IDEMPOTENCY_TTL). An expired key is already
// treated as new, so this only keeps the table small.
type PurgeJobHandler struct {
	pool   db.DBTX
	repo   idempotencyRepository
	ttl    time.Duration
	logger *slog.Logger
}

// NewPurgeJobHandler returns the purge handler.
func NewPurgeJobHandler(pool db.DBTX, ttl time.Duration, logger *slog.Logger) *PurgeJobHandler {
	return &PurgeJobHandler{pool: pool, ttl: ttl, logger: logger}
}

// Kind implements jobs.Handler.
func (h *PurgeJobHandler) Kind() jobs.Kind { return PurgeKind }

// Interval implements jobs.Handler.
func (h *PurgeJobHandler) Interval() time.Duration { return time.Hour }

// Handle implements jobs.Handler.
func (h *PurgeJobHandler) Handle(ctx context.Context, _ json.RawMessage) error {
	n, err := jobs.PurgeInBatches(ctx, func(ctx context.Context, batchSize int32) (int64, error) {
		return h.repo.purgeExpired(ctx, h.pool, h.ttl, batchSize)
	})
	if n > 0 {
		h.logger.InfoContext(ctx, "purged expired idempotency keys", slog.Int64("count", n))
	}
	if err != nil {
		return fmt.Errorf("purge idempotency keys: %w", err)
	}
	return nil
}
