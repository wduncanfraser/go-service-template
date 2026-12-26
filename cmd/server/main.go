// Command server runs the Todo API.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/app"
	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/platform/logging"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

const closeTimeout = 10 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("server failed", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	level := logging.NewLevel(cfg.LogLevel)
	logger := logging.New(os.Stdout, level)
	slog.SetDefault(logger)

	tel, err := telemetry.New(ctx)
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, tel, logger, level)
	if err != nil {
		_ = tel.Shutdown(context.Background())
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		if err := a.Close(closeCtx); err != nil {
			logger.Error("close failed", slog.Any("error", err))
		}
	}()
	return a.Run(ctx)
}
