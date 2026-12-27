package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/config"
)

// setRequired sets the variables that have no default.
func setRequired(t *testing.T) {
	t.Helper()
	t.Setenv("AUTHENTICATION_OAUTH_CLIENTID", "client")
	t.Setenv("AUTHENTICATION_OAUTH_CLIENTSECRET", "secret")
	t.Setenv("AUTHENTICATION_SESSIONSIGNINGKEY", strings.Repeat("01", config.MinSigningKeyBytes))
}

func TestLoadDefaults(t *testing.T) {
	setRequired(t)
	cfg, err := config.Load()
	require.NoError(t, err)
	assert.Empty(t, cfg.Cors.AllowedOrigins, "no cross-origin browser access unless configured")
	assert.Equal(t, "client", cfg.Authentication.OAuth.ClientID)
}

func TestLoadRequiresOAuthCredentials(t *testing.T) {
	for _, unset := range []string{"AUTHENTICATION_OAUTH_CLIENTID", "AUTHENTICATION_OAUTH_CLIENTSECRET"} {
		t.Run(unset, func(t *testing.T) {
			setRequired(t)
			t.Setenv(unset, "")
			_, err := config.Load()
			require.Error(t, err)
			assert.Contains(t, err.Error(), unset)
		})
	}
}

func TestLoadRequiresASigningKeyOf32Bytes(t *testing.T) {
	setRequired(t)
	_, err := config.Load()
	require.NoError(t, err, "a 32-byte key is accepted")

	for name, key := range map[string]string{
		"unset":     "",
		"too short": "6819b57a326945c1968f45236589",
		"not hex":   strings.Repeat("g", 64),
		"odd":       strings.Repeat("a", 65),
	} {
		t.Run(name, func(t *testing.T) {
			setRequired(t)
			t.Setenv("AUTHENTICATION_SESSIONSIGNINGKEY", key)
			_, err := config.Load()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "AUTHENTICATION_SESSIONSIGNINGKEY")
			if key != "" {
				assert.NotContains(t, err.Error(), key, "the key is never echoed")
			}
		})
	}
}

func TestLoadRefusesAnythingButOrigins(t *testing.T) {
	for _, origins := range []string{
		"*", "http://localhost:5173,https://*.example.com", "localhost:5173", "https://app.example.com/",
	} {
		t.Run(origins, func(t *testing.T) {
			setRequired(t)
			t.Setenv("CORS_ALLOWEDORIGINS", origins)
			_, err := config.Load()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "CORS_ALLOWEDORIGINS")
		})
	}
}

func TestLoadAcceptsOrigins(t *testing.T) {
	setRequired(t)
	t.Setenv("CORS_ALLOWEDORIGINS", "http://localhost:5173, https://app.example.com")
	_, err := config.Load()
	require.NoError(t, err)
}

func TestLoadJobsDefaultsAndDurations(t *testing.T) {
	setRequired(t)
	cfg, err := config.Load()
	require.NoError(t, err)
	assert.Equal(t, config.Jobs{Workers: 8, Retention: 14 * 24 * time.Hour, PollInterval: time.Second}, cfg.Jobs)

	t.Setenv("JOBS_RETENTION", "72h")
	t.Setenv("JOBS_POLL_INTERVAL", "500ms")
	cfg, err = config.Load()
	require.NoError(t, err)
	assert.Equal(t, 72*time.Hour, cfg.Jobs.Retention)
	assert.Equal(t, 500*time.Millisecond, cfg.Jobs.PollInterval)
}

func TestLoadLogLevel(t *testing.T) {
	t.Run("accepts a level in any case", func(t *testing.T) {
		setRequired(t)
		t.Setenv("LOG_LEVEL", "debug")
		cfg, err := config.Load()
		require.NoError(t, err)
		assert.Equal(t, "debug", cfg.LogLevel)
	})
	t.Run("refuses an unknown level", func(t *testing.T) {
		setRequired(t)
		t.Setenv("LOG_LEVEL", "verbose")
		_, err := config.Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "LOG_LEVEL")
	})
}

func TestLoadRefusesInvalidJobSettings(t *testing.T) {
	for name, value := range map[string]string{"JOBS_WORKERS": "-1", "JOBS_RETENTION": "0s", "JOBS_POLL_INTERVAL": "0s"} {
		t.Run(name, func(t *testing.T) {
			setRequired(t)
			t.Setenv(name, value)
			_, err := config.Load()
			require.Error(t, err)
			assert.Contains(t, err.Error(), name)
		})
	}
}

func TestLoadIdempotencyTTL(t *testing.T) {
	setRequired(t)
	cfg, err := config.Load()
	require.NoError(t, err)
	assert.Equal(t, 24*time.Hour, cfg.Idempotency.TTL)

	t.Setenv("IDEMPOTENCY_TTL", "90m")
	cfg, err = config.Load()
	require.NoError(t, err)
	assert.Equal(t, 90*time.Minute, cfg.Idempotency.TTL)

	t.Setenv("IDEMPOTENCY_TTL", "0s")
	_, err = config.Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "IDEMPOTENCY_TTL")
}

func TestLoadDatabaseStatementTimeout(t *testing.T) {
	setRequired(t)
	cfg, err := config.Load()
	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, cfg.Database.StatementTimeout)

	t.Setenv("DATABASE_STATEMENTTIMEOUT", "2m")
	cfg, err = config.Load()
	require.NoError(t, err)
	assert.Equal(t, 2*time.Minute, cfg.Database.StatementTimeout)

	t.Setenv("DATABASE_STATEMENTTIMEOUT", "0s")
	_, err = config.Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_STATEMENTTIMEOUT")
}
