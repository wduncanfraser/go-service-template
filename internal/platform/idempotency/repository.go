package idempotency

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// idempotencyRepository runs idempotency_key queries, for this package only: services use Keys. Every method takes
// the db.DBTX to run on, so the caller decides the transaction boundary. Times are the database's (now()), so
// replicas with skewed clocks agree on which keys have expired.
type idempotencyRepository struct{}

// claim inserts key's row, or takes over a row of the same key older than ttl. Run it in the create's transaction:
// the row is then locked until that commits, and a concurrent request with the same key waits here for it.
//
// Returns true if this request owns the key now, false if a live row has it.
func (idempotencyRepository) claim(ctx context.Context, q db.DBTX, key Key, ttl time.Duration) (bool, error) {
	owned, err := db.New(q).ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{
		UserID: key.UserID, Key: key.Key, Fingerprint: key.Fingerprint, TtlSeconds: ttl.Seconds(),
	})
	return owned > 0, repository.Wrap(err)
}

// get returns key's live row, as committed by the request that owns it, or repository.ErrNotFound.
func (idempotencyRepository) get(ctx context.Context, q db.DBTX, key Key) (storedKey, error) {
	row, err := db.New(q).GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{UserID: key.UserID, Key: key.Key})
	if err != nil {
		return storedKey{}, repository.Wrap(err)
	}
	stored := storedKey{Fingerprint: row.Fingerprint}
	if row.ResponseStatus.Valid && row.ResponseBody != nil {
		stored.Response = &Response{Status: int(row.ResponseStatus.Int32), Body: []byte(*row.ResponseBody)}
	}
	return stored, nil
}

// complete stores the response a retry of key replays. Run it in the transaction that claimed it.
func (idempotencyRepository) complete(ctx context.Context, q db.DBTX, key Key, response Response) error {
	status := int32(response.Status) //nolint:gosec // an HTTP status fits
	return repository.Wrap(db.New(q).CompleteIdempotencyKey(ctx, db.CompleteIdempotencyKeyParams{
		UserID: key.UserID, Key: key.Key,
		ResponseStatus: pgtype.Int4{Int32: status, Valid: true}, ResponseBody: new(string(response.Body)),
	}))
}

// purgeExpired deletes up to batchSize of the keys older than ttl: they're expired, and a new request with one of
// them would take it over anyway.
//
// Returns the number deleted.
func (idempotencyRepository) purgeExpired(
	ctx context.Context, q db.DBTX, ttl time.Duration, batchSize int32,
) (int64, error) {
	n, err := db.New(q).PurgeIdempotencyKeys(ctx, db.PurgeIdempotencyKeysParams{
		TtlSeconds: ttl.Seconds(), BatchSize: batchSize,
	})
	return n, repository.Wrap(err)
}
