// Package config loads application configuration from environment variables.
//
// Variables are named <SECTION>_<FIELD> (DATABASE_URL, REDIS_HOST, AUTHENTICATION_OAUTH_CLIENTID, ...).
// DATABASE_URL is a standard postgres:// URL.
package config

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/wduncanfraser/go-service-template/internal/platform/logging"
)

// Config is the root application configuration.
type Config struct {
	Server         Server         `envPrefix:"SERVER_"`
	Cors           Cors           `envPrefix:"CORS_"`
	Authentication Authentication `envPrefix:"AUTHENTICATION_"`
	Database       Database       `envPrefix:"DATABASE_"`
	Redis          Redis          `envPrefix:"REDIS_"`
	OpenFGA        OpenFGA        `envPrefix:"OPENFGA_"`
	Jobs           Jobs           `envPrefix:"JOBS_"`
	Idempotency    Idempotency    `envPrefix:"IDEMPOTENCY_"`
	// LogLevel is a log/slog level name: DEBUG, INFO, WARN or ERROR.
	LogLevel string `env:"LOG_LEVEL" envDefault:"INFO"`
}

// Server configures the HTTP listener and its lifecycle.
type Server struct {
	Port int `env:"PORT" envDefault:"8080"`
	// ManagementPort serves /health/live, /health/ready, /metrics and /logging, apart from the API, so exposing
	// the API port never exposes them. Probes and Prometheus target it; don't route it through an ingress.
	ManagementPort int `env:"MANAGEMENT_PORT" envDefault:"9090"`
	// ShutdownTimeout bounds graceful shutdown: in-flight requests and running jobs get this long to finish.
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"15s"`
	// MaxBodyBytes caps an API request body; a larger one is a 413. Todo payloads are small.
	MaxBodyBytes int64 `env:"MAX_BODY_BYTES" envDefault:"1048576"`
}

// Cors configures allowed browser origins. Allowed origins may send credentials (the session cookie), so
// each must be named in full, scheme included: anything else is refused at startup.
type Cors struct {
	// AllowedOrigins are scheme://host[:port] values, e.g. https://app.example.com.
	// Unset, no origin is allowed: a service that no browser calls needs none.
	AllowedOrigins []string `env:"ALLOWEDORIGINS" envSeparator:","`
}

// origin is a scheme and a host, with an optional port: exactly what a browser sends as Origin.
var origin = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]+)?$`)

// Authentication configures sessions and the OAuth provider.
type Authentication struct {
	SessionCookieName string `env:"SESSIONCOOKIENAME" envDefault:"example-cookie-id"`
	// SessionSigningKey is the hex-encoded HMAC-SHA256 key that signs session cookies. Required, and at least
	// MinSigningKeyBytes long.
	SessionSigningKey string `env:"SESSIONSIGNINGKEY,notEmpty"`
	OAuth             OAuth  `envPrefix:"OAUTH_"`
}

// MinSigningKeyBytes is the shortest session signing key accepted: HMAC-SHA256's output length (RFC 2104).
const MinSigningKeyBytes = 32

// errSigningKey is the error for a signing key that isn't hex or is too short. It never includes the key.
var errSigningKey = fmt.Errorf(
	"AUTHENTICATION_SESSIONSIGNINGKEY must be at least %d bytes of hex (%d characters); generate one with "+
		"openssl rand -hex %d", MinSigningKeyBytes, 2*MinSigningKeyBytes, MinSigningKeyBytes)

// SigningKey decodes SessionSigningKey.
func (a Authentication) SigningKey() ([]byte, error) {
	key, err := hex.DecodeString(a.SessionSigningKey)
	if err != nil || len(key) < MinSigningKeyBytes {
		return nil, errSigningKey
	}
	return key, nil
}

// OAuth configures the Discord OAuth 2.0 client. The client id and secret have no default: the service
// won't start without them, rather than fail at the first sign-in.
type OAuth struct {
	CallbackURL          string `env:"CALLBACKURL" envDefault:"http://localhost:8080/callback"`
	ClientID             string `env:"CLIENTID,notEmpty"`
	ClientSecret         string `env:"CLIENTSECRET,notEmpty"`
	PostLoginRedirectURL string `env:"POSTLOGINREDIRECTURL" envDefault:"http://localhost:5173"`
}

// Database configures the Postgres connection pool.
type Database struct {
	URL      string `env:"URL" envDefault:"postgres://localhost:5432/todo?sslmode=disable"`
	User     string `env:"USER" envDefault:"todo"`
	Password string `env:"PASSWORD" envDefault:"todo"`
	PoolSize int32  `env:"POOLSIZE" envDefault:"10"`
	// StatementTimeout is Postgres's statement_timeout on every pooled connection: a backstop against runaway
	// queries.
	StatementTimeout time.Duration `env:"STATEMENTTIMEOUT" envDefault:"30s"`
}

// Redis configures the Redis session store.
type Redis struct {
	Host     string `env:"HOST" envDefault:"localhost"`
	Port     int    `env:"PORT" envDefault:"6379"`
	Password string `env:"PASSWORD" envDefault:"valkey"`
}

// Addr returns host:port.
func (r Redis) Addr() string { return fmt.Sprintf("%s:%d", r.Host, r.Port) }

// Jobs configures the background job workers.
type Jobs struct {
	// Workers is how many jobs this replica runs at once. 0 runs none; enqueueing still works.
	Workers int `env:"WORKERS" envDefault:"8"`
	// Retention is how long a dead or orphaned job is kept before it's purged.
	Retention time.Duration `env:"RETENTION" envDefault:"336h"`
	// PollInterval is how long an idle worker waits before looking for due jobs again.
	PollInterval time.Duration `env:"POLL_INTERVAL" envDefault:"1s"`
}

// Idempotency configures Idempotency-Key handling.
type Idempotency struct {
	// TTL is how long an Idempotency-Key is remembered; a retry after this creates again.
	TTL time.Duration `env:"TTL" envDefault:"24h"`
}

// OpenFGA configures the authorization store.
//
// StoreID, when set, is used directly and is the recommended way to point at a store: OpenFGA store
// names are not unique. Resolving by StoreName is the convenient default for local dev and tests,
// where provisioning creates exactly one `todo` store; if several stores have the name, the lookup
// fails. Set OPENFGA_STOREID in any shared environment.
type OpenFGA struct {
	APIURL    string `env:"APIURL" envDefault:"http://localhost:8081"`
	StoreName string `env:"STORENAME" envDefault:"todo"`
	StoreID   string `env:"STOREID"`
}

// Load parses Config from the environment.
func Load() (Config, error) {
	cfg, err := env.ParseAs[Config]()
	if err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	if _, err := logging.ParseLevel(cfg.LogLevel); err != nil {
		return Config{}, fmt.Errorf("LOG_LEVEL must be DEBUG, INFO, WARN or ERROR, got %q", cfg.LogLevel)
	}
	if cfg.Server.MaxBodyBytes <= 0 {
		return Config{}, fmt.Errorf("SERVER_MAX_BODY_BYTES must be positive, got %d", cfg.Server.MaxBodyBytes)
	}
	if cfg.Database.StatementTimeout <= 0 {
		return Config{}, fmt.Errorf("DATABASE_STATEMENTTIMEOUT must be positive, got %s", cfg.Database.StatementTimeout)
	}
	if cfg.Jobs.Workers < 0 {
		return Config{}, fmt.Errorf("JOBS_WORKERS must be 0 or more, got %d", cfg.Jobs.Workers)
	}
	if cfg.Jobs.Retention <= 0 || cfg.Jobs.PollInterval <= 0 {
		return Config{}, fmt.Errorf("JOBS_RETENTION and JOBS_POLL_INTERVAL must be positive, got %s and %s",
			cfg.Jobs.Retention, cfg.Jobs.PollInterval)
	}
	if cfg.Idempotency.TTL <= 0 {
		return Config{}, fmt.Errorf("IDEMPOTENCY_TTL must be positive, got %s", cfg.Idempotency.TTL)
	}
	if _, err := cfg.Authentication.SigningKey(); err != nil {
		return Config{}, err
	}
	for _, o := range cfg.Cors.AllowedOrigins {
		if o = strings.TrimSpace(o); o != "" && !origin.MatchString(o) {
			return Config{}, fmt.Errorf(
				"CORS_ALLOWEDORIGINS must list origins such as https://app.example.com (no wildcard or path), got %q", o)
		}
	}
	return cfg, nil
}
