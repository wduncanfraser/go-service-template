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
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
	"github.com/wduncanfraser/go-service-template/internal/platform/logging"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
)

const (
	testSigningKey  = "0101010101010101010101010101010101010101010101010101010101010101"
	testCookieName  = "test-session-cookie"
	defaultTestUser = "test-user-id"
	secondTestUser  = "test-user-id-2"
	// testMaxBodyBytes is the default request body limit.
	testMaxBodyBytes = 1 << 20
	// goodRefreshToken is the only refresh token the Discord stand-in accepts.
	goodRefreshToken = "good-refresh-token"
	// goodAuthCode is the authorization code the Discord stand-in exchanges for a working token.
	goodAuthCode = "good-code"
	// tokenOutageCode makes the stand-in's token endpoint fail with a 503.
	tokenOutageCode = "token-outage"
	// refreshOutageToken is a refresh token the stand-in's token endpoint fails on with a 503.
	refreshOutageToken = "refresh-outage"
	// noExpiryRefreshToken is a refresh token the stand-in refreshes with a response that has no expires_in.
	noExpiryRefreshToken = "no-expiry"
	// identityOutageCode is exchanged for a token that the stand-in's identity endpoint fails on.
	identityOutageCode = "identity-outage"
	// rateLimitedCode and rateLimitedRefreshToken make the stand-in's token endpoint answer with a 429.
	rateLimitedCode         = "rate-limited"
	rateLimitedRefreshToken = "refresh-rate-limited"
	// slowRefreshToken is refreshed like goodRefreshToken, after the stand-in runs its beforeAnsweringRefresh hook.
	slowRefreshToken = "slow-refresh"
)

// Same images as compose.yaml. Dependabot updates compose.yaml but can't see these strings;
// scripts/check-image-pins.sh fails CI if they differ (run it with --fix to sync them).
const (
	postgresImage = "postgres:18-alpine"
	valkeyImage   = "valkey/valkey:9.2-alpine"
	openfgaImage  = "openfga/openfga:v1.23.1"
)

// env is the shared infrastructure, started once for the package in TestMain.
var env struct {
	cfg     config.Config
	fga     *fgaclient.OpenFgaClient
	discord *httptest.Server
	app     *app.App
	server  *httptest.Server
	// management serves the app's ManagementHandler: health probes and metrics.
	management *httptest.Server
	terminates []func()
}

// plain passes an error through unchanged: the error mapper for a database.InTx or idempotency.Run whose callers
// match errors themselves.
func plain[E error](err E) error { return err }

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
	env.management = httptest.NewServer(a.ManagementHandler)
	env.terminates = append(env.terminates, env.server.Close, env.management.Close, func() { _ = a.Close(ctx) })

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
		Server: config.Server{ShutdownTimeout: time.Second, MaxBodyBytes: testMaxBodyBytes},
		Cors:   config.Cors{AllowedOrigins: []string{"http://localhost:5173"}},
		Authentication: config.Authentication{
			SessionCookieName: testCookieName,
			SessionSigningKey: testSigningKey,
		},
		Database: config.Database{
			URL: pgURL, User: "todo", Password: "todo", PoolSize: 5,
			StatementTimeout: 30 * time.Second, // the default
		},
		Redis:   config.Redis{Host: vkHost, Port: vkPort},
		OpenFGA: config.OpenFGA{APIURL: fgaURL, StoreName: "todo"},
		// The default; with none, every key would be expired.
		Idempotency: config.Idempotency{TTL: 24 * time.Hour},
		LogLevel:    "ERROR",
	}
	return nil
}

// newApp builds a service against the shared infrastructure. tp is an optional tracer provider for
// tests that assert on spans.
func newApp(ctx context.Context, tp trace.TracerProvider) (*app.App, error) {
	return newAppWith(ctx, env.cfg, tp)
}

// newAppWith builds another instance of the service with cfg, against the shared infrastructure.
func newAppWith(ctx context.Context, cfg config.Config, tp trace.TracerProvider) (*app.App, error) {
	tel, err := telemetry.NewForTest(tp)
	if err != nil {
		return nil, err
	}
	level := logging.NewLevel("info")
	return app.New(ctx, cfg, tel, logging.New(io.Discard, level), level, app.WithDiscordEndpoints(authn.DiscordEndpoints{
		Authorize: env.discord.URL + "/authorize",
		Token:     env.discord.URL + "/token",
		Identity:  env.discord.URL + "/@me",
	}))
}

// discordTraceContexts counts requests that reached the Discord stand-in carrying a trace context: none should.
var discordTraceContexts atomic.Int64

// beforeRefusingRefresh holds, per refresh token, a func the stand-in runs before refusing a refresh with that
// token. A test uses it to act as a request that refreshed the session first.
var beforeRefusingRefresh sync.Map

// beforeAnsweringRefresh holds a func the stand-in runs before it answers a refresh with slowRefreshToken. A test
// uses it to act while the refresh is in flight: the client giving up, a logout, another request's refresh.
var beforeAnsweringRefresh sync.Map

// discordStandIn serves Discord's token and identity endpoints. The token endpoint refreshes
// goodRefreshToken and slowRefreshToken (and noExpiryRefreshToken, without an expiry) and exchanges goodAuthCode and
// identityOutageCode, fails with a 503 for tokenOutageCode and refreshOutageToken and a 429 for rateLimitedCode and
// rateLimitedRefreshToken, and rejects anything else. The identity endpoint fails with a 503 for the token
// identityOutageCode was exchanged for.
func discordStandIn(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("traceparent") != "" {
		discordTraceContexts.Add(1)
	}
	switch r.URL.Path {
	case "/token":
		discordToken(w, r)
	case "/@me":
		if r.Header.Get("Authorization") == "Bearer "+identityOutageCode+"-token" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"expires": time.Now().Add(7 * 24 * time.Hour),
			"user":    map[string]string{"id": "discord-user", "username": "discord-user"},
		})
	default:
		http.NotFound(w, r)
	}
}

func discordToken(w http.ResponseWriter, r *http.Request) {
	if r.ParseForm() != nil {
		http.NotFound(w, r)
		return
	}
	var accessToken string
	expiresIn := int((7 * 24 * time.Hour).Seconds())
	switch form := r.PostForm; {
	case form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == goodRefreshToken:
		accessToken = "refreshed-access-token"
	case form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == slowRefreshToken:
		if hook, ok := beforeAnsweringRefresh.Load(slowRefreshToken); ok {
			hook.(func())()
		}
		accessToken = "refreshed-access-token"
	case form.Get("grant_type") == "authorization_code" && form.Get("code") == rateLimitedCode,
		form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == rateLimitedRefreshToken:
		w.WriteHeader(http.StatusTooManyRequests)
		return
	case form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == noExpiryRefreshToken:
		accessToken = "refreshed-access-token"
		expiresIn = 0
	case form.Get("grant_type") == "authorization_code" && form.Get("code") == tokenOutageCode,
		form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == refreshOutageToken:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	case form.Get("grant_type") == "authorization_code" &&
		(form.Get("code") == goodAuthCode || form.Get("code") == identityOutageCode):
		accessToken = form.Get("code") + "-token"
	default:
		if hook, ok := beforeRefusingRefresh.Load(form.Get("refresh_token")); ok {
			hook.(func())()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
		return
	}
	body := map[string]any{
		"access_token":  accessToken,
		"token_type":    "Bearer",
		"refresh_token": "next-refresh-token",
	}
	if expiresIn > 0 {
		body["expires_in"] = expiresIn
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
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

// resetDB truncates every table but dbmate's, so each test starts empty and a new table needs no change here.
// OpenFGA tuples are left in place: ids are random per test, so leftovers never collide.
const truncateAllTables = `DO $$ BEGIN EXECUTE (
	SELECT 'TRUNCATE TABLE ' || string_agg(format('%I', tablename), ', ')
	FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations'
); END $$`

func resetDB(t *testing.T) {
	t.Helper()
	_, err := env.app.Pool.Exec(context.Background(), truncateAllTables)
	require.NoError(t, err)
}

// runDueJobs runs the jobs that are due, as a worker would (the test app runs none of its own). Use it for enqueued
// jobs. The recurring ones are registered by the first run in the process, and a later resetDB deletes them, so a
// test runs a recurring job's handler directly.
func runDueJobs(t *testing.T) {
	t.Helper()
	env.app.Jobs.RunDue(t.Context(), 100)
}

// jobCount returns how many jobs of kind exist, due or not.
func jobCount(t *testing.T, kind jobs.Kind) int {
	t.Helper()
	var count int
	require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT count(*) FROM job WHERE kind = $1", kind.Name).
		Scan(&count))
	return count
}

// client is an HTTP client for one test user. Redirects are not followed, so tests can assert on
// redirects such as the one after sign-in.
type client struct {
	t      *testing.T
	http   *http.Client
	cookie string
}

// newClient signs in as userID by writing a session straight to Redis and signing its cookie.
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
	require.NoError(t, authn.NewSessionStore(env.app.Redis).Write(context.Background(), id, session))
	key, err := env.cfg.Authentication.SigningKey()
	require.NoError(t, err)
	return authn.NewSigner(key).Sign(id)
}

// anonymousClient is a client with no session. Like every test client, it checks each /api/v1 response against the
// contract (contractCheckingTransport).
func anonymousClient(t *testing.T) *client {
	return &client{t: t, http: &http.Client{
		Transport:     contractCheckingTransport{base: http.DefaultTransport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// get sends a GET to path (outside /api/v1) with the client's cookie.
func (c *client) get(path string) *http.Response {
	c.t.Helper()
	return c.send(http.MethodGet, path)
}

// send sends a request with no body to path (not under /api/v1), with the client's cookie, and returns the response
// unread.
func (c *client) send(method, path string) *http.Response {
	c.t.Helper()
	req, err := http.NewRequest(method, env.server.URL+path, nil)
	require.NoError(c.t, err)
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.http.Do(req)
	require.NoError(c.t, err)
	c.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// createListRaw posts body to create a todo list as contentType (none when empty), for tests of the body
// itself, and returns the response unread.
func (c *client) createListRaw(contentType string, body io.Reader) *http.Response {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodPost, env.server.URL+app.APIBasePath+"/todo-lists", body)
	require.NoError(c.t, err)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Cookie", c.cookie)
	resp, err := c.http.Do(req)
	require.NoError(c.t, err)
	c.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// do sends a request to /api/v1<path> with an optional JSON body and decodes a JSON response into out.
func (c *client) do(method, path string, body any, out any) *http.Response {
	c.t.Helper()
	return c.doWith(method, path, nil, body, out)
}

// doWith is do with extra request headers.
func (c *client) doWith(method, path string, headers http.Header, body any, out any) *http.Response {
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
	for name, values := range headers {
		req.Header[name] = values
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
