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

// Pinger is a dependency the health check asks whether it answers.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Handler reports healthy (200) only if Postgres, Valkey and OpenFGA all answer, else 503.
// Results are cached for a second so a scrape storm can't hammer the dependencies.
func Handler(pool *pgxpool.Pool, rdb *redis.Client, openfga Pinger) http.Handler {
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
		health.WithCheck(health.Check{
			Name:  "openfga",
			Check: openfga.Ping,
		}),
	)
	return health.NewHandler(checker)
}
