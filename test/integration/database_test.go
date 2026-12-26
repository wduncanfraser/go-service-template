//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/platform/database"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

// sqlStateQueryCanceled is what Postgres reports when statement_timeout cancels a statement.
const sqlStateQueryCanceled = "57014"

// smallPool opens a one-connection pool with the given statement timeout, the way the service opens its own.
func smallPool(t *testing.T, statementTimeout time.Duration) *pgxpool.Pool {
	t.Helper()
	cfg := env.cfg.Database
	cfg.PoolSize = 1
	cfg.StatementTimeout = statementTimeout
	tel, err := telemetry.NewForTest(nil)
	require.NoError(t, err)
	pool, err := database.NewPool(t.Context(), cfg, tel)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func TestStatementTimeoutCancelsLongStatements(t *testing.T) {
	pool := smallPool(t, 200*time.Millisecond)

	_, err := pool.Exec(t.Context(), "SELECT pg_sleep(2)")
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, sqlStateQueryCanceled, pgErr.Code)
}

func TestPanicInTransactionReturnsTheConnection(t *testing.T) {
	pool := smallPool(t, time.Second)

	assert.Panics(t, func() {
		_, _ = database.InTx(t.Context(), pool, func(pgx.Tx) (struct{}, error) { panic("boom") }, plain[error])
	})

	// The pool has one connection: this waits forever if the panic kept it.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	got, err := database.InTx(ctx, pool, func(tx pgx.Tx) (int, error) {
		var n int
		return n, tx.QueryRow(ctx, "SELECT 1").Scan(&n)
	}, plain[error])
	require.NoError(t, err)
	assert.Equal(t, 1, got)
}
