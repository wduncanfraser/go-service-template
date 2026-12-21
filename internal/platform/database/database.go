// Package database owns the Postgres connection pool and the transaction helper services use.
package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

// DB is what services need from the pool: run queries directly (db.DBTX) or begin a transaction.
// *pgxpool.Pool satisfies it.
type DB interface {
	db.DBTX
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// NewPool opens a traced pool and pings it, failing fast if the database is unreachable.
//
// The pool is fixed-size (min = max = PoolSize), matching the Kotlin template's R2DBC pool.
func NewPool(ctx context.Context, cfg config.Database, tel *telemetry.Telemetry) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	poolCfg.ConnConfig.User = cfg.User
	poolCfg.ConnConfig.Password = cfg.Password
	poolCfg.MaxConns = cfg.PoolSize
	poolCfg.MinConns = cfg.PoolSize
	// Emit a client span per query, parented to the current request span.
	poolCfg.ConnConfig.Tracer = otelpgx.NewTracer(
		otelpgx.WithTracerProvider(tel.TracerProvider),
		otelpgx.WithMeterProvider(tel.MeterProvider),
	)

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	// Pool gauges (acquired/idle/total/max connections, acquire wait) on /metrics.
	if err := otelpgx.RecordStats(pool, otelpgx.WithStatsMeterProvider(tel.MeterProvider)); err != nil {
		pool.Close()
		return nil, fmt.Errorf("record pool stats: %w", err)
	}
	return pool, nil
}

// InTx runs fn in a transaction, committing if it returns a nil error and rolling back otherwise.
//
// This replaces the Kotlin template's resultTransactionCoroutine: in Go a returned error already is
// the rollback signal, so no exception round-trip or tracing-context capture is needed. fn's error is
// returned unwrapped so callers can match it with errors.Is/As.
func InTx[T any](ctx context.Context, pool DB, fn func(tx pgx.Tx) (T, error)) (T, error) {
	return inTx(ctx, pool, pgx.TxOptions{}, fn)
}

// readSnapshot is a read-only transaction whose statements all see one snapshot.
var readSnapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// InReadSnapshot runs fn in a REPEATABLE READ READ ONLY transaction, so every statement in fn sees the
// same snapshot. Use it when several reads must agree, such as a paged listing's count and page.
//
// InTx doesn't give that: under Postgres's default isolation (READ COMMITTED) each statement takes a
// new snapshot, so a write committed between two statements is visible to the second only. A
// read-only REPEATABLE READ transaction never fails with a serialization error.
func InReadSnapshot[T any](ctx context.Context, pool DB, fn func(tx pgx.Tx) (T, error)) (T, error) {
	return inTx(ctx, pool, readSnapshot, fn)
}

func inTx[T any](ctx context.Context, pool DB, opts pgx.TxOptions, fn func(tx pgx.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return zero, fmt.Errorf("begin transaction: %w", err)
	}
	result, err := fn(tx)
	if err != nil {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			return zero, errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
		}
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, fmt.Errorf("commit transaction: %w", err)
	}
	return result, nil
}
