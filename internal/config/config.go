// Package config loads application configuration from environment variables.
//
// Variables are named <SECTION>_<FIELD> (DATABASE_URL, REDIS_HOST, AUTHENTICATION_OAUTH_CLIENTID, ...).
// DATABASE_URL is a standard postgres:// URL.
package config

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

// Config is the root application configuration.
type Config struct {
	Server         Server         `envPrefix:"SERVER_"`
	Cors           Cors           `envPrefix:"CORS_"`
	Authentication Authentication `envPrefix:"AUTHENTICATION_"`
	Database       Database       `envPrefix:"DATABASE_"`
	Redis          Redis          `envPrefix:"REDIS_"`
	OpenFGA        OpenFGA        `envPrefix:"OPENFGA_"`
	// LogLevel is a log/slog level name: DEBUG, INFO, WARN or ERROR.
	LogLevel string `env:"LOG_LEVEL" envDefault:"INFO"`
}

// Server configures the HTTP listener and its lifecycle.
type Server struct {
	Port int `env:"PORT" envDefault:"8080"`
	// ShutdownTimeout bounds graceful shutdown: in-flight requests get this long to finish.
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"15s"`
	// MaxBodyBytes caps an API request body; a larger one is a 413. Todo payloads are small.
	MaxBodyBytes int64 `env:"MAX_BODY_BYTES" envDefault:"1048576"`
}

// Cors configures allowed browser origins. Allowed origins may send credentials (the session cookie), so
// each must be named: a wildcard is refused at startup.
type Cors struct {
	// AllowedHosts are host[:port] values; both http and https origins are allowed for each.
	// Unset, no origin is allowed: a service that no browser calls needs none.
	AllowedHosts []string `env:"ALLOWEDHOSTS" envSeparator:","`
}

// Authentication configures sessions and the OAuth provider.
type Authentication struct {
	SessionCookieName string `env:"SESSIONCOOKIENAME" envDefault:"example-cookie-id"`
	// SessionSigningKey is a hex-encoded HMAC key used to sign session cookies.
	SessionSigningKey string `env:"SESSIONSIGNINGKEY" envDefault:"6819b57a326945c1968f45236589"`
	OAuth             OAuth  `envPrefix:"OAUTH_"`
}

// SigningKey decodes SessionSigningKey.
func (a Authentication) SigningKey() ([]byte, error) {
	key, err := hex.DecodeString(a.SessionSigningKey)
	if err != nil {
		return nil, fmt.Errorf("AUTHENTICATION_SESSIONSIGNINGKEY must be hex: %w", err)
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
}

// Redis configures the Valkey (Redis-compatible) session store.
type Redis struct {
	Host     string `env:"HOST" envDefault:"localhost"`
	Port     int    `env:"PORT" envDefault:"6379"`
	Password string `env:"PASSWORD" envDefault:"valkey"`
}

// Addr returns host:port.
func (r Redis) Addr() string { return fmt.Sprintf("%s:%d", r.Host, r.Port) }

// OpenFGA configures the authorization store.
//
// StoreID, when set, is used directly and is the recommended way to point at a store: OpenFGA store
// names are not unique, so resolving by StoreName (the convenient default for local dev and tests,
// where provisioning creates exactly one `todo` store) picks the first match if duplicates exist.
// Prefer setting OPENFGA_STOREID in any shared environment.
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
	if cfg.Server.MaxBodyBytes <= 0 {
		return Config{}, fmt.Errorf("SERVER_MAX_BODY_BYTES must be positive, got %d", cfg.Server.MaxBodyBytes)
	}
	for _, host := range cfg.Cors.AllowedHosts {
		if strings.Contains(host, "*") {
			return Config{}, fmt.Errorf("CORS_ALLOWEDHOSTS must name each host, got %q", host)
		}
	}
	return cfg, nil
}
