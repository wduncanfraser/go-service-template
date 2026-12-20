// Package health serves the /health readiness endpoint.
package health

import (
	"context"
	"net/http"
	"time"

	"github.com/alexliesenfeld/health"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

const checkTimeout = 2 * time.Second

// Handler reports healthy (200) only if Postgres and Valkey both answer a ping, else 503.
// Results are cached for a second so a scrape storm can't hammer the dependencies.
func Handler(pool *pgxpool.Pool, rdb *redis.Client) http.Handler {
	checker := health.NewChecker(
		health.WithCacheDuration(time.Second),
		health.WithTimeout(checkTimeout),
		health.WithCheck(health.Check{
			Name:  "postgres",
			Check: func(ctx context.Context) error { return pool.Ping(ctx) },
		}),
		health.WithCheck(health.Check{
			Name:  "valkey",
			Check: func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		}),
	)
	return health.NewHandler(checker)
}
