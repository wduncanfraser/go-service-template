package idempotency

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// StoredKey is a key's row as a retry finds it: the first request's fingerprint, and the response to replay (nil
// for a row no create finished).
type StoredKey struct {
	Fingerprint string
	Response    *Response
}

// Repository runs idempotency_key queries. Every method takes the db.DBTX to run on, so the caller decides the
// transaction boundary. Times are the database's (now()), so replicas with skewed clocks agree on which keys have
// expired.
type Repository struct{}

// NewRepository returns a Repository.
func NewRepository() *Repository { return &Repository{} }

// Claim inserts key's row, or takes over a row of the same key older than ttl. Run it in the create's transaction:
// the row is then locked until that commits, and a concurrent request with the same key waits here for it.
//
// Returns true if this request owns the key now, false if a live row has it.
func (r *Repository) Claim(ctx context.Context, q db.DBTX, key Key, ttl time.Duration) (bool, error) {
	owned, err := db.New(q).ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{
		UserID: key.UserID, Key: key.Key, Fingerprint: key.Fingerprint, TtlSeconds: ttl.Seconds(),
	})
	return owned > 0, repository.Wrap(err)
}

// Get returns key's live row, as committed by the request that owns it, or repository.ErrNotFound.
func (r *Repository) Get(ctx context.Context, q db.DBTX, key Key) (StoredKey, error) {
	row, err := db.New(q).GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{UserID: key.UserID, Key: key.Key})
	if err != nil {
		return StoredKey{}, repository.Wrap(err)
	}
	stored := StoredKey{Fingerprint: row.Fingerprint}
	if row.ResponseStatus.Valid && row.ResponseBody != nil {
		stored.Response = &Response{Status: int(row.ResponseStatus.Int32), Body: []byte(*row.ResponseBody)}
	}
	return stored, nil
}

// Complete stores the response a retry of key replays. Run it in the transaction that claimed it.
func (r *Repository) Complete(ctx context.Context, q db.DBTX, key Key, response Response) error {
	status := int32(response.Status) //nolint:gosec // an HTTP status fits
	return repository.Wrap(db.New(q).CompleteIdempotencyKey(ctx, db.CompleteIdempotencyKeyParams{
		UserID: key.UserID, Key: key.Key,
		ResponseStatus: pgtype.Int4{Int32: status, Valid: true}, ResponseBody: new(string(response.Body)),
	}))
}

// PurgeExpired deletes the keys older than ttl: they're expired, and a new request with one of them would take it
// over anyway.
//
// Returns the number deleted.
func (r *Repository) PurgeExpired(ctx context.Context, q db.DBTX, ttl time.Duration) (int64, error) {
	n, err := db.New(q).PurgeIdempotencyKeys(ctx, ttl.Seconds())
	return n, repository.Wrap(err)
}
