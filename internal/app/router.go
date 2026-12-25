package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/jackc/pgx/v5/pgxpool"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"
	"github.com/redis/go-redis/v9"
	"github.com/rs/cors"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	apispec "github.com/wduncanfraser/go-service-template/api"
	"github.com/wduncanfraser/go-service-template/internal/authn"
	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/core/api"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
	"github.com/wduncanfraser/go-service-template/internal/platform/health"
	"github.com/wduncanfraser/go-service-template/internal/platform/httpx"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
	"github.com/wduncanfraser/go-service-template/internal/todo"
	"github.com/wduncanfraser/go-service-template/internal/todolist"
)

// APIBasePath is where the OpenAPI operations are mounted.
const APIBasePath = "/api/v1"

// Aliases give the embedded handlers distinct field names in apiServer.
type (
	todoListHandler = todolist.Handler
	todoHandler     = todo.Handler
)

// apiServer composes the feature handlers into the single generated StrictServerInterface by
// embedding: each feature implements its own operations, and the compiler checks the union covers
// every operation in the spec (see the assertion below).
type apiServer struct {
	*todoListHandler
	*todoHandler
}

var _ genapi.StrictServerInterface = apiServer{}

type routerDeps struct {
	cfg           config.Config
	logger        *slog.Logger
	telemetry     *telemetry.Telemetry
	pool          *pgxpool.Pool
	redis         *redis.Client
	openfga       health.Pinger
	authenticator *authn.Authenticator
	api           apiServer
}

// newRouter assembles every route and the middleware around them.
//
// Request flow: otelhttp (server span) -> request id -> access log -> panic recovery -> CORS -> mux.
// Under /api/v1: session check (401 without one) -> body limit (413) -> OpenAPI request validation ->
// idempotency fingerprint -> generated parameter binding -> feature handler.
func newRouter(d routerDeps) (http.Handler, error) {
	errs := api.ErrorWriter{Logger: d.logger}

	apiMux := http.NewServeMux()
	genapi.HandlerWithOptions(
		genapi.NewStrictHandlerWithOptions(d.api, nil, genapi.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  errs.WriteBadRequest,
			ResponseErrorHandlerFunc: errs.WriteError,
		}),
		genapi.StdHTTPServerOptions{
			BaseURL:          APIBasePath,
			BaseRouter:       apiMux,
			ErrorHandlerFunc: errs.WriteBadRequest,
		},
	)
	validator, err := requestValidator(errs)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	limitBody := httpx.LimitBody(d.cfg.Server.MaxBodyBytes, func(w http.ResponseWriter, r *http.Request) {
		errs.WriteError(w, r, api.BodyTooLarge(nil))
	})
	mux.Handle(APIBasePath+"/",
		d.authenticator.RequireSession(limitBody(validator(
			idempotency.FingerprintRequests(otelhttp.RouteMiddleware(apiMux))))))
	d.authenticator.RegisterRoutes(mux)
	mux.Handle("GET /health/live", health.LiveHandler())
	mux.Handle("GET /health/ready", health.ReadyHandler(d.pool, d.redis, d.openfga))
	mux.Handle("GET /metrics", d.telemetry.MetricsHandler())
	mux.HandleFunc("GET /swagger", swaggerUI)
	mux.HandleFunc("GET /swagger/todo.yaml", swaggerSpec)

	h := otelhttp.RouteMiddleware(mux)
	h = corsMiddleware(d.cfg.Cors).Handler(h)
	h = edge(h, d.logger, errs.WriteServerError)
	h = otelhttp.NewHandler(h, "http.server",
		otelhttp.WithTracerProvider(d.telemetry.TracerProvider),
		otelhttp.WithMeterProvider(d.telemetry.MeterProvider),
		otelhttp.WithPropagators(d.telemetry.Propagator),
		otelhttp.WithRouteTracking(),
		otelhttp.WithSpanNameFormatter(spanName),
	)
	return h, nil
}

// requestValidator checks every API request against the OpenAPI spec (parameter types and bounds,
// required body fields, string lengths) before it reaches the generated binding. Violations are 400
// Problem Details; a path the spec lacks is a 404, and a method the path lacks a 405 with an Allow
// header. Authentication is the session middleware's job, so the spec's security scheme is accepted
// here as-is.
func requestValidator(errs api.ErrorWriter) (func(http.Handler) http.Handler, error) {
	spec, err := openapi3.NewLoader().LoadFromData(apispec.TodoYAML)
	if err != nil {
		return nil, fmt.Errorf("load openapi spec: %w", err)
	}
	if err := spec.Validate(context.Background()); err != nil {
		return nil, fmt.Errorf("invalid openapi spec: %w", err)
	}
	// Route on paths alone, as the validator does with DoNotValidateServers: the spec's server URL is
	// the local one, and APIBasePath is stripped before lookup.
	spec.Servers = nil
	specRouter, err := gorillamux.NewRouter(spec)
	if err != nil {
		return nil, fmt.Errorf("route openapi spec: %w", err)
	}
	return nethttpmiddleware.OapiRequestValidatorWithOptions(spec, &nethttpmiddleware.Options{
		DoNotValidateServers: true,
		Prefix:               APIBasePath,
		Options: openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
		},
		ErrorHandlerWithOpts: func(
			_ context.Context, err error, w http.ResponseWriter, r *http.Request, opts nethttpmiddleware.ErrorHandlerOpts,
		) {
			if errors.Is(err, routers.ErrMethodNotAllowed) {
				w.Header().Set("Allow", strings.Join(allowedMethods(specRouter, r), ", "))
				errs.WriteError(w, r, api.MethodNotAllowed(r.Method+" isn't allowed on "+r.URL.Path))
				return
			}
			if opts.StatusCode == http.StatusNotFound {
				errs.WriteError(w, r, api.NotFound("No route for "+r.Method+" "+r.URL.Path))
				return
			}
			if problem := bodyProblem(err); problem != nil {
				errs.WriteError(w, r, problem)
				return
			}
			errs.WriteError(w, r, contractViolation(err))
		},
	}), nil
}

// bodyProblem picks out the body errors that aren't a 400: one over the limit (413), and a Content-Type
// other than application/json (415). kin-openapi reports the latter only by its reason text.
func bodyProblem(err error) *api.Error {
	if maxBytes := new(http.MaxBytesError); errors.As(err, &maxBytes) {
		return api.BodyTooLarge(err)
	}
	var reqErr *openapi3filter.RequestError
	if errors.As(err, &reqErr) && reqErr.RequestBody != nil &&
		strings.HasPrefix(reqErr.Reason, "header Content-Type has unexpected value") {
		return api.UnsupportedMediaType(err)
	}
	return nil
}

// specMethods are the methods an API path can define.
var specMethods = []string{
	http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
}

// allowedMethods lists the methods the spec defines for r's path, for the Allow header of a 405.
func allowedMethods(specRouter routers.Router, r *http.Request) []string {
	probe := r.Clone(r.Context())
	probe.URL.Path = strings.TrimPrefix(r.URL.Path, APIBasePath)
	var allowed []string
	for _, method := range specMethods {
		probe.Method = method
		if _, _, err := specRouter.FindRoute(probe); err == nil {
			allowed = append(allowed, method)
		}
	}
	return allowed
}

func corsMiddleware(cfg config.Cors) *cors.Cors {
	origins := make(map[string]bool, len(cfg.AllowedOrigins))
	for _, origin := range cfg.AllowedOrigins {
		if origin = strings.TrimSpace(origin); origin != "" {
			origins[origin] = true
		}
	}
	// Credentials: the session is a cookie, so a cross-origin call can't authenticate without them. A request
	// from any other origin is still served, without CORS headers: the browser enforces CORS, and a non-browser
	// client that sends Origin isn't refused.
	// A function, not AllowedOrigins: rs/cors reads an empty AllowedOrigins as every origin.
	return cors.New(cors.Options{
		AllowOriginFunc: func(origin string) bool { return origins[origin] },
		AllowedMethods:  []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete},
		AllowedHeaders:  []string{"Content-Type", "Authorization", "If-Match", "Idempotency-Key", "X-Request-Id"},
		// The version for the next If-Match, and the id to quote in a report.
		ExposedHeaders:   []string{"ETag", "X-Request-Id"},
		AllowCredentials: true,
	})
}

// spanName names server spans "<METHOD> <route>" once the mux has matched a route.
func spanName(_ string, r *http.Request) string {
	if r.Pattern != "" {
		if strings.Contains(r.Pattern, " ") {
			return r.Pattern
		}
		return r.Method + " " + r.Pattern
	}
	return r.Method
}

const swaggerHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Todo API</title>
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css">
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
  <script>window.ui = SwaggerUIBundle({ url: "/swagger/todo.yaml", dom_id: "#swagger-ui" });</script>
</body>
</html>`

func swaggerUI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(swaggerHTML))
}

func swaggerSpec(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(apispec.TodoYAML)
}

// edge wraps h in the middleware every request passes through: the request id, then the access log, then panic
// recovery. Recovery sits inside the access log, so a panicked request is still logged, with its 500.
func edge(h http.Handler, logger *slog.Logger, serverError http.HandlerFunc) http.Handler {
	h = httpx.Recover(logger, serverError)(h)
	h = httpx.AccessLog(logger)(h)
	return httpx.RequestID(h)
}
