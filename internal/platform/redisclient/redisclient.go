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

// New builds and instruments the client. It connects on first use, not here, so the service
// starts while Redis is down; /health/ready reports it unready until Redis answers.
func New(cfg config.Redis, tel *telemetry.Telemetry) (*redis.Client, error) {
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr(),
		Password: cfg.Password,
		// Bound each wait, so a slow or unreachable Valkey fails requests instead of holding them.
		DialTimeout:  dialTimeout,
		ReadTimeout:  commandTimeout,
		WriteTimeout: commandTimeout,
	})
	// A client span per command, parented to the current request span, plus command metrics.
	if err := redisotel.InstrumentTracing(client, redisotel.WithTracerProvider(tel.TracerProvider)); err != nil {
		return nil, fmt.Errorf("instrument redis tracing: %w", err)
	}
	if err := redisotel.InstrumentMetrics(client, redisotel.WithMeterProvider(tel.MeterProvider)); err != nil {
		return nil, fmt.Errorf("instrument redis metrics: %w", err)
	}
	return client, nil
}
