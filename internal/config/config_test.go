package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/config"
)

func setOAuth(t *testing.T) {
	t.Helper()
	t.Setenv("AUTHENTICATION_OAUTH_CLIENTID", "client")
	t.Setenv("AUTHENTICATION_OAUTH_CLIENTSECRET", "secret")
}

func TestLoadDefaults(t *testing.T) {
	setOAuth(t)
	cfg, err := config.Load()
	require.NoError(t, err)
	assert.Empty(t, cfg.Cors.AllowedHosts, "no cross-origin browser access unless configured")
	assert.Equal(t, "client", cfg.Authentication.OAuth.ClientID)
}

func TestLoadRequiresOAuthCredentials(t *testing.T) {
	for _, unset := range []string{"AUTHENTICATION_OAUTH_CLIENTID", "AUTHENTICATION_OAUTH_CLIENTSECRET"} {
		t.Run(unset, func(t *testing.T) {
			setOAuth(t)
			t.Setenv(unset, "")
			_, err := config.Load()
			require.Error(t, err)
			assert.Contains(t, err.Error(), unset)
		})
	}
}

func TestLoadRefusesWildcardOrigins(t *testing.T) {
	for _, hosts := range []string{"*", "localhost:5173,*.example.com"} {
		t.Run(hosts, func(t *testing.T) {
			setOAuth(t)
			t.Setenv("CORS_ALLOWEDHOSTS", hosts)
			_, err := config.Load()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "CORS_ALLOWEDHOSTS")
		})
	}
}
