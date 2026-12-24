// Package health serves the /health/live and /health/ready endpoints.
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

// LiveHandler is the liveness endpoint: 200 whenever the process answers HTTP. It checks no dependency, so an
// outage takes the service out of rotation (ReadyHandler) instead of getting it restarted.
func LiveHandler() http.Handler {
	return health.NewHandler(health.NewChecker())
}

// ReadyHandler is the readiness endpoint: 200 only if Postgres, Redis and OpenFGA all answer, else 503.
// Results are cached for a second so a scrape storm can't hammer the dependencies.
func ReadyHandler(pool *pgxpool.Pool, rdb *redis.Client, openfga Pinger) http.Handler {
	checker := health.NewChecker(
		health.WithCacheDuration(time.Second),
		health.WithTimeout(checkTimeout),
		health.WithCheck(health.Check{
			Name:  "postgres",
			Check: func(ctx context.Context) error { return pool.Ping(ctx) },
		}),
		health.WithCheck(health.Check{
			Name:  "redis",
			Check: func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		}),
		health.WithCheck(health.Check{
			Name:  "openfga",
			Check: openfga.Ping,
		}),
	)
	return health.NewHandler(checker)
}
