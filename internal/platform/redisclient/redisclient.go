// Package redisclient builds the traced Redis client backing the session store.
package redisclient

import (
	"fmt"
	"time"

	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

const (
	dialTimeout    = 5 * time.Second
	commandTimeout = 2 * time.Second
)

// Options are the client's settings: each attempt's waits are bounded, and the context's deadline is honored, so a
// caller can bound a command's retries as a whole (the session store does).
func Options(addr, password string) *redis.Options {
	return &redis.Options{
		Addr:     addr,
		Password: password,
		// Bound each wait, so a slow or unreachable Valkey fails requests instead of holding them.
		DialTimeout:  dialTimeout,
		ReadTimeout:  commandTimeout,
		WriteTimeout: commandTimeout,
		// Without it, go-redis ignores the context's deadline for connecting, reading and writing.
		ContextTimeoutEnabled: true,
	}
}

// New builds and instruments the client. It connects on first use, not here, so the service
// starts while Redis is down; /health/ready reports it unready until Redis answers.
func New(cfg config.Redis, tel *telemetry.Telemetry) (*redis.Client, error) {
	client := redis.NewClient(Options(cfg.Addr(), cfg.Password))
	// A client span per command, parented to the current request span, plus command metrics.
	if err := redisotel.InstrumentTracing(client, redisotel.WithTracerProvider(tel.TracerProvider)); err != nil {
		return nil, fmt.Errorf("instrument redis tracing: %w", err)
	}
	if err := redisotel.InstrumentMetrics(client, redisotel.WithMeterProvider(tel.MeterProvider)); err != nil {
		return nil, fmt.Errorf("instrument redis metrics: %w", err)
	}
	return client, nil
}
