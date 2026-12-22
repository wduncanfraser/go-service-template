//go:build integration

// Package integration runs the assembled service over real HTTP against real Postgres, Valkey and
// OpenFGA, each started in a container (Docker required). Run with `make test-integration`.
package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/amacneil/dbmate/v2/pkg/dbmate"
	_ "github.com/amacneil/dbmate/v2/pkg/driver/postgres" // registers the dbmate postgres driver
	"github.com/google/uuid"
	fgaclient "github.com/openfga/go-sdk/client"
	"github.com/openfga/language/pkg/go/transformer"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcopenfga "github.com/testcontainers/testcontainers-go/modules/openfga"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcvalkey "github.com/testcontainers/testcontainers-go/modules/valkey"
	"go.opentelemetry.io/otel/trace"

	"github.com/wduncanfraser/go-service-template/internal/app"
	"github.com/wduncanfraser/go-service-template/internal/authn"
	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

const (
	testSigningKey  = "0101010101010101010101010101010101010101010101010101010101010101"
	testCookieName  = "test-session-cookie"
	defaultTestUser = "test-user-id"
	secondTestUser  = "test-user-id-2"
	// goodRefreshToken is the only refresh token the Discord stand-in accepts.
	goodRefreshToken = "good-refresh-token"
)

// Same images as compose.yaml. Dependabot updates compose.yaml but can't see these strings;
// scripts/check-image-pins.sh fails CI if they differ (run it with --fix to sync them).
const (
	postgresImage = "postgres:18-alpine"
	valkeyImage   = "valkey/valkey:8.1-alpine"
	openfgaImage  = "openfga/openfga:v1.23.1"
)

// env is the shared infrastructure, started once for the package in TestMain.
var env struct {
	cfg        config.Config
	fga        *fgaclient.OpenFgaClient
	discord    *httptest.Server
	app        *app.App
	server     *httptest.Server
	terminates []func()
}

func TestMain(m *testing.M) {
	code, err := run(m)
	if err != nil {
		log.Printf("integration setup failed: %v", err)
		code = 1
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	ctx := context.Background()
	defer func() {
		for i := len(env.terminates) - 1; i >= 0; i-- {
			env.terminates[i]()
		}
	}()

	if err := startInfrastructure(ctx); err != nil {
		return 1, err
	}
	env.discord = httptest.NewServer(http.HandlerFunc(discordStandIn))
	env.terminates = append(env.terminates, env.discord.Close)
	a, err := newApp(ctx, nil)
	if err != nil {
		return 1, err
	}
	env.app = a
	env.server = httptest.NewServer(a.Handler)
	env.terminates = append(env.terminates, env.server.Close, func() { _ = a.Close(ctx) })

	return m.Run(), nil
}

func startInfrastructure(ctx context.Context) error {
	pg, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase("todo"), tcpostgres.WithUsername("todo"), tcpostgres.WithPassword("todo"),
		tcpostgres.BasicWaitStrategies(),
	)
	env.terminates = append(env.terminates, func() { _ = testcontainers.TerminateContainer(pg) })
	if err != nil {
		return fmt.Errorf("start postgres: %w", err)
	}
	pgURL, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return err
	}
	if err := migrate(pgURL); err != nil {
		return err
	}

	vk, err := tcvalkey.Run(ctx, valkeyImage)
	env.terminates = append(env.terminates, func() { _ = testcontainers.TerminateContainer(vk) })
	if err != nil {
		return fmt.Errorf("start valkey: %w", err)
	}
	vkURL, err := vk.ConnectionString(ctx)
	if err != nil {
		return err
	}

	fga, err := tcopenfga.Run(ctx, openfgaImage)
	env.terminates = append(env.terminates, func() { _ = testcontainers.TerminateContainer(fga) })
	if err != nil {
		return fmt.Errorf("start openfga: %w", err)
	}
	fgaURL, err := fga.HttpEndpoint(ctx)
	if err != nil {
		return err
	}
	if env.fga, err = provisionFGA(ctx, fgaURL); err != nil {
		return err
	}

	vkHost, vkPort, err := hostPort(vkURL)
	if err != nil {
		return err
	}
	env.cfg = config.Config{
		Server: config.Server{ShutdownTimeout: time.Second},
		Authentication: config.Authentication{
			SessionCookieName: testCookieName,
			SessionSigningKey: testSigningKey,
		},
		Database: config.Database{URL: pgURL, User: "todo", Password: "todo", PoolSize: 5},
		Redis:    config.Redis{Host: vkHost, Port: vkPort},
		OpenFGA:  config.OpenFGA{APIURL: fgaURL, StoreName: "todo"},
		LogLevel: "ERROR",
	}
	return nil
}

// newApp builds a service against the shared infrastructure. tp is an optional tracer provider for
// tests that assert on spans.
func newApp(ctx context.Context, tp trace.TracerProvider) (*app.App, error) {
	tel, err := telemetry.NewForTest(tp)
	if err != nil {
		return nil, err
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return app.New(ctx, env.cfg, tel, logger, app.WithDiscordEndpoints(authn.DiscordEndpoints{
		Authorize: env.discord.URL + "/authorize",
		Token:     env.discord.URL + "/token",
		Identity:  env.discord.URL + "/@me",
	}))
}

// discordStandIn serves Discord's token endpoint for refreshes: goodRefreshToken gets a new 7-day
// token, any other refresh token is rejected.
func discordStandIn(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/token" || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "refresh_token" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.PostForm.Get("refresh_token") != goodRefreshToken {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  "refreshed-access-token",
		"token_type":    "Bearer",
		"refresh_token": "next-refresh-token",
		"expires_in":    int((7 * 24 * time.Hour).Seconds()),
	})
}

// migrate applies db/migrations with dbmate, exactly as compose and CI do.
func migrate(pgURL string) error {
	u, err := url.Parse(pgURL)
	if err != nil {
		return err
	}
	db := dbmate.New(u)
	db.MigrationsDir = []string{filepath.Join(repoRoot(), "db", "migrations")}
	db.AutoDumpSchema = false
	db.Log = io.Discard
	db.WaitBefore = true
	if err := db.Migrate(); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// provisionFGA creates the `todo` store and writes fga/authorization-model.fga, as fga-provision
// does in compose.
func provisionFGA(ctx context.Context, apiURL string) (*fgaclient.OpenFgaClient, error) {
	client, err := fgaclient.NewSdkClient(&fgaclient.ClientConfiguration{ApiUrl: apiURL})
	if err != nil {
		return nil, err
	}
	store, err := client.CreateStore(ctx).Body(fgaclient.ClientCreateStoreRequest{Name: "todo"}).Execute()
	if err != nil {
		return nil, fmt.Errorf("create store: %w", err)
	}
	if err := client.SetStoreId(store.GetId()); err != nil {
		return nil, err
	}
	dsl, err := os.ReadFile(filepath.Join(repoRoot(), "fga", "authorization-model.fga"))
	if err != nil {
		return nil, err
	}
	modelJSON, err := transformer.TransformDSLToJSON(string(dsl))
	if err != nil {
		return nil, fmt.Errorf("transform model: %w", err)
	}
	var model fgaclient.ClientWriteAuthorizationModelRequest
	if err := json.Unmarshal([]byte(modelJSON), &model); err != nil {
		return nil, err
	}
	if _, err := client.WriteAuthorizationModel(ctx).Body(model).Execute(); err != nil {
		return nil, fmt.Errorf("write model: %w", err)
	}
	return client, nil
}

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func hostPort(rawURL string) (string, int, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", 0, err
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return "", 0, err
	}
	var p int
	_, err = fmt.Sscanf(port, "%d", &p)
	return host, p, err
}

// resetDB truncates every table, so each test starts empty. OpenFGA tuples are left in place: ids
// are random per test, so leftovers never collide.
func resetDB(t *testing.T) {
	t.Helper()
	_, err := env.app.Pool.Exec(context.Background(), "TRUNCATE TABLE todo, todo_list")
	require.NoError(t, err)
}

// client is an HTTP client for one test user. Redirects are not followed, so tests can assert on
// the 302 to /login.
type client struct {
	t      *testing.T
	http   *http.Client
	cookie string
}

// newClient signs in as userID by writing a session straight to Valkey and signing its cookie.
func newClient(t *testing.T, userID string) *client {
	t.Helper()
	refresh := "unused"
	c := anonymousClient(t)
	c.cookie = testCookieName + "=" + sessionCookie(t, userID, 7*24*time.Hour, &refresh)
	return c
}

// sessionCookie writes a session for userID that expires after ttl and returns its signed cookie
// value.
func sessionCookie(t *testing.T, userID string, ttl time.Duration, refreshToken *string) string {
	t.Helper()
	id := uuid.NewString()
	session := authn.UserSession{
		UserID:       userID,
		AccessToken:  "test-access-token",
		RefreshToken: refreshToken,
		Expiration:   time.Now().Add(ttl),
	}
	require.NoError(t, authn.NewSessionStore(env.app.Valkey).Write(context.Background(), id, session))
	key, err := env.cfg.Authentication.SigningKey()
	require.NoError(t, err)
	return authn.NewSigner(key).Sign(id)
}

func anonymousClient(t *testing.T) *client {
	return &client{t: t, http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// do sends a request to /api/v1<path> with an optional JSON body and decodes a JSON response into out.
func (c *client) do(method, path string, body any, out any) *http.Response {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(c.t, err)
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, env.server.URL+app.APIBasePath+path, reader)
	require.NoError(c.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.http.Do(req)
	require.NoError(c.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(c.t, err)
	if out != nil && len(raw) > 0 {
		require.NoError(c.t, json.Unmarshal(raw, out), "body: %s", raw)
	}
	return resp
}

// fgaTuples lists stored tuples matching the filter as "user|relation|object".
func fgaTuples(t *testing.T, object, user, relation string) []string {
	t.Helper()
	req := fgaclient.ClientReadRequest{Object: &object}
	if user != "" {
		req.User = &user
	}
	if relation != "" {
		req.Relation = &relation
	}
	var out []string
	var token *string
	for {
		resp, err := env.fga.Read(context.Background()).Body(req).
			Options(fgaclient.ClientReadOptions{ContinuationToken: token}).Execute()
		require.NoError(t, err)
		for _, tuple := range resp.GetTuples() {
			k := tuple.GetKey()
			out = append(out, k.User+"|"+k.Relation+"|"+k.Object)
		}
		next := resp.GetContinuationToken()
		if next == "" {
			return out
		}
		token = &next
	}
}

// grant writes a user relation on a list directly, as a sharing feature would.
func grant(t *testing.T, userID, relation, listID string) {
	t.Helper()
	_, err := env.fga.Write(context.Background()).Body(fgaclient.ClientWriteRequest{
		Writes: []fgaclient.ClientTupleKey{{User: "user:" + userID, Relation: relation, Object: "todo_list:" + listID}},
	}).Execute()
	require.NoError(t, err)
}
