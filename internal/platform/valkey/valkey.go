// Package valkey builds the traced Valkey (Redis-protocol) client backing the session store.
package valkey

import (
	"fmt"

	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"

	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

// NewClient builds and instruments the client. It connects on first use, not here, so the service
// starts while Valkey is down; /health reports it unready until Valkey answers.
func NewClient(cfg config.Redis, tel *telemetry.Telemetry) (*redis.Client, error) {
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr(),
		Password: cfg.Password,
	})
	// A client span per command, parented to the current request span, plus command metrics.
	if err := redisotel.InstrumentTracing(client, redisotel.WithTracerProvider(tel.TracerProvider)); err != nil {
		return nil, fmt.Errorf("instrument valkey tracing: %w", err)
	}
	if err := redisotel.InstrumentMetrics(client, redisotel.WithMeterProvider(tel.MeterProvider)); err != nil {
		return nil, fmt.Errorf("instrument valkey metrics: %w", err)
	}
	return client, nil
}
