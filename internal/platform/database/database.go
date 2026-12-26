// Package database owns the Postgres connection pool and the transaction helper services use.
package database

import (
	"context"
	"fmt"
	"strconv"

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

// NewPool opens a traced pool. It doesn't wait for the database: connections open in the background and on
// first use, so the service starts while Postgres is down and /health/ready reports it unready until it answers.
//
// The pool is fixed-size (min = max = PoolSize), and every connection has statement_timeout set to
// StatementTimeout, so a runaway query fails and gives its connection back. There's no acquire timeout: a wait
// for a connection ends with the caller's context (a request's is cancelled when the client goes away, and each
// job run has its kind's timeout).
func NewPool(ctx context.Context, cfg config.Database, tel *telemetry.Telemetry) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	poolCfg.ConnConfig.User = cfg.User
	poolCfg.ConnConfig.Password = cfg.Password
	poolCfg.MaxConns = cfg.PoolSize
	poolCfg.MinConns = cfg.PoolSize
	// Postgres cancels any statement that runs longer, so a runaway query can't hold a connection.
	poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(cfg.StatementTimeout.Milliseconds(), 10)
	// Emit a client span per query, parented to the current request span.
	poolCfg.ConnConfig.Tracer = otelpgx.NewTracer(
		otelpgx.WithTracerProvider(tel.TracerProvider),
		otelpgx.WithMeterProvider(tel.MeterProvider),
	)

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	// Pool gauges (acquired/idle/total/max connections, acquire wait) on /metrics.
	if err := otelpgx.RecordStats(pool, otelpgx.WithStatsMeterProvider(tel.MeterProvider)); err != nil {
		pool.Close()
		return nil, fmt.Errorf("record pool stats: %w", err)
	}
	return pool, nil
}

// InTx runs fn in a transaction, committing if it returns a nil error and rolling back otherwise, including when
// fn panics.
//
// A returned error is the rollback signal. fn's error is returned unchanged; a failed begin or commit is converted by
// fromErr, so the caller's error type covers every failure. E should be an interface type: a nil pointer of a
// concrete type isn't a nil error.
func InTx[T any, E error](ctx context.Context, pool DB, fn func(tx pgx.Tx) (T, E), fromErr func(error) E) (T, E) {
	return inTx(ctx, pool, pgx.TxOptions{}, fn, fromErr)
}

// readSnapshot is a read-only transaction whose statements all see one snapshot.
var readSnapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// InReadSnapshot runs fn in a REPEATABLE READ READ ONLY transaction, so every statement in fn sees the
// same snapshot. Use it when several reads must agree, such as a paged listing's count and page. Errors are as for
// InTx.
//
// InTx doesn't give that: under Postgres's default isolation (READ COMMITTED) each statement takes a
// new snapshot, so a write committed between two statements is visible to the second only. A
// read-only REPEATABLE READ transaction never fails with a serialization error.
func InReadSnapshot[T any, E error](
	ctx context.Context, pool DB, fn func(tx pgx.Tx) (T, E), fromErr func(error) E,
) (T, E) {
	return inTx(ctx, pool, readSnapshot, fn, fromErr)
}

func inTx[T any, E error](
	ctx context.Context, pool DB, opts pgx.TxOptions, fn func(tx pgx.Tx) (T, E), fromErr func(error) E,
) (T, E) {
	var zero T
	var noErr E
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return zero, fromErr(fmt.Errorf("begin transaction: %w", err))
	}
	// A panic in fn skips the rollback below; without this, the connection would never return to the pool. After a
	// commit or a rollback it does nothing.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	result, fnErr := fn(tx)
	if error(fnErr) != nil {
		// fn's error stands. If the rollback fails too, pgx closes the connection, so nothing is left to undo.
		_ = tx.Rollback(ctx)
		return zero, fnErr
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, fromErr(fmt.Errorf("commit transaction: %w", err))
	}
	return result, noErr
}
