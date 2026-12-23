// Package app wires the service together: it builds every dependency explicitly, mounts the routes
// and runs the HTTP server.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/wduncanfraser/go-service-template/internal/authn"
	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/platform/database"
	"github.com/wduncanfraser/go-service-template/internal/platform/httpx"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
	"github.com/wduncanfraser/go-service-template/internal/platform/redisclient"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
	"github.com/wduncanfraser/go-service-template/internal/todo"
	"github.com/wduncanfraser/go-service-template/internal/todolist"
)

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
)

// App is the assembled service.
type App struct {
	Handler   http.Handler
	Pool      *pgxpool.Pool
	Redis     *redis.Client
	Jobs      *jobs.Worker
	Telemetry *telemetry.Telemetry
	logger    *slog.Logger
	cfg       config.Config
}

// Option changes how New builds the service.
type Option func(*options)

type options struct {
	discord authn.DiscordEndpoints
}

// WithDiscordEndpoints points the OAuth flow at other endpoints than Discord's, such as a test
// stand-in.
func WithDiscordEndpoints(endpoints authn.DiscordEndpoints) Option {
	return func(o *options) { o.discord = endpoints }
}

// New builds the service and assembles the HTTP handler. It doesn't wait for Postgres, Redis or
// OpenFGA: each is connected on first use, and /health reports the service unready until all three
// answer. tel is passed in so tests can supply in-memory
// providers; production builds it with telemetry.New.
func New(
	ctx context.Context, cfg config.Config, tel *telemetry.Telemetry, logger *slog.Logger, opts ...Option,
) (*App, error) {
	o := options{discord: authn.DefaultDiscordEndpoints()}
	for _, opt := range opts {
		opt(&o)
	}
	signingKey, err := cfg.Authentication.SigningKey()
	if err != nil {
		return nil, err
	}

	pool, err := database.NewPool(ctx, cfg.Database, tel)
	if err != nil {
		return nil, err
	}
	rdb, err := redisclient.New(cfg.Redis, tel)
	if err != nil {
		pool.Close()
		return nil, err
	}
	httpClient := httpx.NewClient(tel)
	authz, err := authorization.NewOpenFGAService(cfg.OpenFGA, httpClient, tel.Tracer(), logger)
	if err != nil {
		pool.Close()
		_ = rdb.Close()
		return nil, err
	}

	authenticator := authn.NewAuthenticator(
		cfg.Authentication,
		authn.NewSigner(signingKey),
		authn.NewSessionStore(rdb),
		authn.NewDiscordProvider(cfg.Authentication.OAuth, httpClient, o.discord),
		logger,
	)
	idemRepo := idempotency.NewRepository()
	var worker *jobs.Worker
	worker, err = jobs.NewWorker(pool, cfg.Jobs, tel, logger,
		authorization.NewDeleteTuplesJobHandler(authz),
		jobs.NewPurgeHandler(pool, cfg.Jobs.Retention, func() []string { return worker.Kinds() }, logger),
		idempotency.NewPurgeJobHandler(pool, idemRepo, cfg.Idempotency.TTL, logger),
	)
	if err != nil {
		pool.Close()
		_ = rdb.Close()
		return nil, err
	}

	idem := idempotency.NewKeys(idemRepo, cfg.Idempotency.TTL)
	todoSvc := todo.NewService(pool, todo.NewRepository(), authz, idem)
	todoListSvc := todolist.NewService(pool, todolist.NewRepository(), authz, idem)

	handler, err := newRouter(routerDeps{
		cfg:           cfg,
		logger:        logger,
		telemetry:     tel,
		pool:          pool,
		redis:         rdb,
		openfga:       authz,
		authenticator: authenticator,
		api: apiServer{
			todoListHandler: todolist.NewHandler(todoListSvc),
			todoHandler:     todo.NewHandler(todoSvc),
		},
	})
	if err != nil {
		pool.Close()
		_ = rdb.Close()
		return nil, err
	}

	return &App{Handler: handler, Pool: pool, Redis: rdb, Jobs: worker, Telemetry: tel, logger: logger, cfg: cfg}, nil
}

// Run serves HTTP and runs the job workers until ctx is cancelled, then shuts down gracefully: in-flight
// requests and running jobs get Server.ShutdownTimeout to finish. A job still running then is reclaimed by
// another worker once its lease passes.
func (a *App) Run(ctx context.Context) error {
	srv := &http.Server{
		Addr:              net.JoinHostPort("", strconv.Itoa(a.cfg.Server.Port)),
		Handler:           a.Handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}

	errCh := make(chan error, 1)
	go func() {
		a.logger.InfoContext(ctx, "listening", slog.String("addr", srv.Addr))
		errCh <- srv.ListenAndServe()
	}()

	workersCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	workersDone := make(chan struct{})
	go func() {
		a.Jobs.Run(workersCtx)
		close(workersDone)
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	a.logger.InfoContext(ctx, "shutting down")
	stopWorkers()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.Server.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	if err := <-errCh; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", err)
	}
	select {
	case <-workersDone:
	case <-shutdownCtx.Done():
		a.logger.WarnContext(ctx, "jobs still running at shutdown; they'll be reclaimed when their leases pass")
	}
	return nil
}

// Close releases connections and flushes telemetry.
func (a *App) Close(ctx context.Context) error {
	a.Pool.Close()
	return errors.Join(a.Redis.Close(), a.Telemetry.Shutdown(ctx))
}
