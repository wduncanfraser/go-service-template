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
	// Handler serves the API, sign-in and logout on the server port.
	Handler http.Handler
	// ManagementHandler serves /health/live, /health/ready, /metrics and /logging on the management port.
	ManagementHandler http.Handler
	Pool              *pgxpool.Pool
	Redis             *redis.Client
	Jobs              *jobs.Worker
	Telemetry         *telemetry.Telemetry
	logger            *slog.Logger
	cfg               config.Config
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
// OpenFGA: each is connected on first use, and /health/ready reports the service unready until all
// three answer. tel is passed in so tests can supply in-memory providers; production builds it with
// telemetry.New.
func New(
	ctx context.Context, cfg config.Config, tel *telemetry.Telemetry, logger *slog.Logger, level *slog.LevelVar,
	opts ...Option,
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
		authn.NewDiscordProvider(cfg.Authentication.OAuth, httpx.NewExternalClient(tel), o.discord),
		logger,
	)
	var worker *jobs.Worker
	worker, err = jobs.NewWorker(pool, cfg.Jobs, tel, logger,
		authorization.NewDeleteTuplesJobHandler(authz),
		jobs.NewPurgeJobHandler(pool, cfg.Jobs.Retention, func() []string { return worker.Kinds() }, logger),
		idempotency.NewPurgeJobHandler(pool, cfg.Idempotency.TTL, logger),
	)
	if err != nil {
		pool.Close()
		_ = rdb.Close()
		return nil, err
	}

	idem := idempotency.NewKeys(cfg.Idempotency.TTL)
	todoSvc := todo.NewService(pool, todo.NewRepository(), authz, idem)
	todoListSvc := todolist.NewService(pool, todolist.NewRepository(), authz, idem)

	deps := routerDeps{
		cfg:           cfg,
		logger:        logger,
		level:         level,
		telemetry:     tel,
		pool:          pool,
		redis:         rdb,
		openfga:       authz,
		authenticator: authenticator,
		api: apiServer{
			todoListHandler: todolist.NewHandler(todoListSvc),
			todoHandler:     todo.NewHandler(todoSvc),
		},
	}
	handler, err := newRouter(deps)
	if err != nil {
		pool.Close()
		_ = rdb.Close()
		return nil, err
	}

	return &App{
		Handler: handler, ManagementHandler: newManagementRouter(deps),
		Pool: pool, Redis: rdb, Jobs: worker, Telemetry: tel, logger: logger, cfg: cfg,
	}, nil
}

// Run serves HTTP and runs the job workers until ctx is cancelled, then shuts down gracefully: in-flight
// requests and running jobs get Server.ShutdownTimeout to finish. Jobs still running then are cancelled, and
// another worker reclaims each once its lease passes. The management server closes last, so the probes keep
// answering while the API drains; a failure of either server ends Run.
func (a *App) Run(ctx context.Context) error {
	srv := a.newServer(ctx, a.cfg.Server.Port, a.Handler)
	mgmt := a.newServer(ctx, a.cfg.Server.ManagementPort, a.ManagementHandler)
	errCh := a.serve(ctx, srv)
	mgmtErrCh := a.serve(ctx, mgmt)
	// Closed last, on every return. Probes and scrapes are short: closing ends any still in flight.
	defer func() { _ = mgmt.Close() }()

	workersCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	jobCtx, abortJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer abortJobs()
	workersDone := make(chan struct{})
	go func() {
		a.Jobs.Run(workersCtx, jobCtx)
		close(workersDone)
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case err := <-mgmtErrCh:
		_ = srv.Close()
		return fmt.Errorf("management server: %w", err)
	case <-ctx.Done():
	}

	a.logger.InfoContext(ctx, "shutting down")
	stopWorkers()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.Server.ShutdownTimeout)
	defer cancel()
	err := srv.Shutdown(shutdownCtx)
	if err != nil {
		err = fmt.Errorf("graceful shutdown: %w", err)
	} else if serveErr := <-errCh; !errors.Is(serveErr, http.ErrServerClosed) {
		err = fmt.Errorf("http server: %w", serveErr)
	}
	select {
	case <-workersDone:
	case <-shutdownCtx.Done():
		a.logger.WarnContext(ctx, "jobs still running at shutdown; cancelling them, they'll be reclaimed when "+
			"their leases pass")
	}
	return err
}

// newServer is an HTTP server for handler on port, with the service's header and idle timeouts.
func (a *App) newServer(ctx context.Context, port int, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              net.JoinHostPort("", strconv.Itoa(port)),
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
}

// serve runs srv in the background, and returns the channel its ListenAndServe error arrives on.
func (a *App) serve(ctx context.Context, srv *http.Server) <-chan error {
	errCh := make(chan error, 1)
	go func() {
		a.logger.InfoContext(ctx, "listening", slog.String("addr", srv.Addr))
		errCh <- srv.ListenAndServe()
	}()
	return errCh
}

// poolCloseWait is the longest Close waits for borrowed database connections to come back.
const poolCloseWait = 5 * time.Second

// Close releases connections and flushes telemetry. It stops waiting for the database pool after poolCloseWait,
// or when ctx ends: a request or job still holding a connection then can't keep the process from exiting. Redis
// is closed and telemetry flushed either way.
func (a *App) Close(ctx context.Context) error {
	closed := make(chan struct{})
	go func() {
		a.Pool.Close()
		close(closed)
	}()
	wait, cancel := context.WithTimeout(ctx, poolCloseWait)
	defer cancel()
	var poolErr error
	select {
	case <-closed:
	case <-wait.Done():
		poolErr = errors.New("database pool didn't close in time: a request or job still holds a connection")
	}
	return errors.Join(poolErr, a.Redis.Close(), a.Telemetry.Shutdown(ctx))
}
