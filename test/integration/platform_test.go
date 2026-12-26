//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/wduncanfraser/go-service-template/internal/app"
	"github.com/wduncanfraser/go-service-template/internal/authn"
	"github.com/wduncanfraser/go-service-template/internal/config"
	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
	"github.com/wduncanfraser/go-service-template/internal/platform/database"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
	"github.com/wduncanfraser/go-service-template/internal/platform/logging"
	"github.com/wduncanfraser/go-service-template/internal/platform/telemetry"
	"github.com/wduncanfraser/go-service-template/internal/todolist"
)

func TestTransactions(t *testing.T) {
	t.Run("InTx rolls back on error", func(t *testing.T) {
		resetDB(t)
		ctx := context.Background()
		id := uuid.New()
		sentinel := errors.New("abort")

		_, err := database.InTx(ctx, env.app.Pool, func(tx pgx.Tx) (struct{}, error) {
			_, err := db.New(tx).InsertTodoList(ctx, db.InsertTodoListParams{ID: id, Name: "rolled back", CreatedByUserID: "u"})
			require.NoError(t, err)
			return struct{}{}, sentinel
		}, plain[error])
		require.ErrorIs(t, err, sentinel)

		_, err = db.New(env.app.Pool).GetTodoList(ctx, id)
		assert.ErrorIs(t, repository.Wrap(err), repository.ErrNotFound)
	})

	t.Run("a create rolls back when the owner tuple fails", func(t *testing.T) {
		resetDB(t)
		service := todolist.NewService(env.app.Pool, todolist.NewRepository(), failingWrites{}, idempotency.NewKeys(time.Hour))

		_, err := service.Create(context.Background(), defaultTestUser, todolist.ForCreate{Name: "Orphan"}, nil)
		require.ErrorIs(t, err, authorization.ErrWriteFailed)

		var rows int
		require.NoError(t, env.app.Pool.QueryRow(context.Background(), "SELECT count(*) FROM todo_list").Scan(&rows))
		assert.Zero(t, rows, "the insert was rolled back")
	})

	// A paged listing's count and page come from one snapshot: a list committed by another connection
	// mid-transaction is invisible to both.
	t.Run("InReadSnapshot hides concurrent writes", func(t *testing.T) {
		resetDB(t)
		ctx := context.Background()
		repo := todolist.NewRepository()
		existing, later := uuid.New(), uuid.New()
		_, err := db.New(env.app.Pool).InsertTodoList(ctx, db.InsertTodoListParams{ID: existing, Name: "existing", CreatedByUserID: "u"})
		require.NoError(t, err)
		ids := []uuid.UUID{existing, later}

		totals, err := database.InReadSnapshot(ctx, env.app.Pool, func(tx pgx.Tx) ([2]int64, error) {
			before, err := repo.ListByIDs(ctx, tx, ids, 20, 1)
			require.NoError(t, err)
			_, err = db.New(env.app.Pool).InsertTodoList(ctx, db.InsertTodoListParams{ID: later, Name: "later", CreatedByUserID: "u"})
			require.NoError(t, err)
			after, err := repo.ListByIDs(ctx, tx, ids, 20, 1)
			require.NoError(t, err)
			assert.Len(t, after.Data, 1)
			return [2]int64{before.TotalRows, after.TotalRows}, nil
		}, plain[error])
		require.NoError(t, err)
		assert.Equal(t, [2]int64{1, 1}, totals)
	})
}

func TestRepositoryErrorClassification(t *testing.T) {
	resetDB(t)
	ctx := context.Background()

	_, err := db.New(env.app.Pool).InsertTodo(ctx, db.InsertTodoParams{
		ID: uuid.New(), Name: "orphan", TodoListID: uuid.New(), CreatedByUserID: "u",
	})
	assert.ErrorIs(t, repository.Wrap(err), repository.ErrConstraintViolation, "foreign key violation")

	assert.ErrorIs(t, repository.ExpectOne(db.New(env.app.Pool).DeleteTodoList(ctx, uuid.New())), repository.ErrNotFound)
}

// failingWrites is an authorization service whose tuple writes fail; Create calls nothing else.
type failingWrites struct{ authorization.Service }

func (failingWrites) WriteTuples(context.Context, ...authorization.Tuple) error {
	return fmt.Errorf("%w: unavailable", authorization.ErrWriteFailed)
}

func TestRowLocks(t *testing.T) {
	t.Run("waits for the holder to commit", func(t *testing.T) {
		resetDB(t)
		ctx := context.Background()
		id := uuid.New()
		_, err := db.New(env.app.Pool).InsertTodoList(ctx, db.InsertTodoListParams{ID: id, Name: "before", CreatedByUserID: "u"})
		require.NoError(t, err)

		holder, err := env.app.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = holder.Rollback(ctx) }()
		_, err = db.New(holder).GetTodoListForUpdate(ctx, id)
		require.NoError(t, err)

		type locked struct {
			row db.TodoList
			err error
		}
		waiter := make(chan locked, 1)
		go func() {
			row, err := database.InTx(ctx, env.app.Pool, func(tx pgx.Tx) (db.TodoList, error) {
				return db.New(tx).GetTodoListForUpdate(ctx, id)
			}, plain[error])
			waiter <- locked{row, err}
		}()
		select {
		case <-waiter:
			t.Fatal("the second lock was granted while the first was held")
		case <-time.After(100 * time.Millisecond):
		}

		_, err = db.New(holder).UpdateTodoList(ctx, db.UpdateTodoListParams{ID: id, Name: "after", CreatedByUserID: "u", Version: 1})
		require.NoError(t, err)
		require.NoError(t, holder.Commit(ctx))

		result := <-waiter
		require.NoError(t, result.err)
		assert.Equal(t, "after", result.row.Name, "the waiter reads the committed row")
	})

	// A todo insert's foreign key check takes FOR KEY SHARE on its list until it commits; the update lock doesn't wait
	// for it.
	t.Run("doesn't wait on a todo being created", func(t *testing.T) {
		resetDB(t)
		ctx := context.Background()
		id := uuid.New()
		_, err := db.New(env.app.Pool).InsertTodoList(ctx, db.InsertTodoListParams{ID: id, Name: "list", CreatedByUserID: "u"})
		require.NoError(t, err)

		creating, err := env.app.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = creating.Rollback(ctx) }()
		_, err = creating.Exec(ctx, "SELECT 1 FROM todo_list WHERE id = $1 FOR KEY SHARE", id)
		require.NoError(t, err)

		_, err = database.InTx(ctx, env.app.Pool, func(tx pgx.Tx) (db.TodoList, error) {
			require.NoError(t, repository.SetLocalLockTimeout(ctx, tx, 100*time.Millisecond))
			row, err := db.New(tx).GetTodoListForUpdate(ctx, id)
			return row, repository.Wrap(err)
		}, plain[error])
		assert.NoError(t, err)
	})

	t.Run("gives up after the lock timeout", func(t *testing.T) {
		resetDB(t)
		ctx := context.Background()
		id := uuid.New()
		_, err := db.New(env.app.Pool).InsertTodoList(ctx, db.InsertTodoListParams{ID: id, Name: "locked", CreatedByUserID: "u"})
		require.NoError(t, err)

		holder, err := env.app.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = holder.Rollback(ctx) }()
		_, err = db.New(holder).GetTodoListForUpdate(ctx, id)
		require.NoError(t, err)

		_, err = database.InTx(ctx, env.app.Pool, func(tx pgx.Tx) (db.TodoList, error) {
			require.NoError(t, repository.SetLocalLockTimeout(ctx, tx, 100*time.Millisecond))
			row, err := db.New(tx).GetTodoListForUpdate(ctx, id)
			return row, repository.Wrap(err)
		}, plain[error])
		assert.ErrorIs(t, err, repository.ErrLockTimeout)
	})
}

// TestRequestTracing checks that database, Redis and OpenFGA spans nest under the request's server
// span, and that consecutive requests get separate traces.
func TestRequestTracing(t *testing.T) {
	resetDB(t)
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	traced, err := newApp(context.Background(), tp)
	require.NoError(t, err)
	srv := httptest.NewServer(traced.Handler)
	t.Cleanup(func() {
		srv.Close()
		_ = traced.Close(context.Background())
	})

	c := newClient(t, defaultTestUser)
	request := func() {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/todo-lists", nil)
		require.NoError(t, err)
		req.Header.Set("Cookie", c.cookie)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
	request()
	request()

	var servers []sdktrace.ReadOnlySpan
	for _, s := range recorder.Ended() {
		if s.Name() == "GET /api/v1/todo-lists" {
			servers = append(servers, s)
		}
	}
	require.Len(t, servers, 2, "one server span per request, named by route")
	assert.NotEqual(t, servers[0].SpanContext().TraceID(), servers[1].SpanContext().TraceID())

	traceID := servers[0].SpanContext().TraceID()
	var sawFGA, sawDB, sawRedis bool
	for _, s := range recorder.Ended() {
		if s.SpanContext().TraceID() != traceID {
			continue
		}
		name := s.Name()
		sawFGA = sawFGA || name == "openfga.listObjects"
		sawRedis = sawRedis || strings.EqualFold(name, "get")
		for _, attr := range s.Attributes() {
			if attr.Key == "db.system.name" || attr.Key == "db.system" {
				sawDB = sawDB || attr.Value.AsString() == "postgresql"
			}
		}
	}
	assert.True(t, sawFGA, "openfga span in request trace")
	assert.True(t, sawDB, "postgres span in request trace")
	assert.True(t, sawRedis, "redis span in request trace")
}

// status GETs url and returns the response's status.
func status(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestManagementPort(t *testing.T) {
	t.Run("serves the health probes", func(t *testing.T) {
		assert.Equal(t, http.StatusOK, status(t, env.management.URL+"/health/live"))
		assert.Equal(t, http.StatusOK, status(t, env.management.URL+"/health/ready"))
		assert.Equal(t, http.StatusNotFound, status(t, env.management.URL+"/health"),
			"probes use /health/live and /health/ready")
	})

	t.Run("serves the metrics, including the API's", func(t *testing.T) {
		// Make one API call so HTTP server metrics exist.
		newClient(t, defaultTestUser).do(http.MethodGet, "/todos", nil, nil)

		resp, err := http.Get(env.management.URL + "/metrics")
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		for _, metric := range []string{"http_server_request_duration_seconds", "pgxpool_total_connections", "db_client_operation_duration_seconds", "go_goroutines"} {
			assert.Contains(t, string(body), metric)
		}
	})

	t.Run("serves nothing else", func(t *testing.T) {
		assert.Equal(t, http.StatusNotFound, status(t, env.management.URL+app.APIBasePath+"/todo-lists"))
		assert.Equal(t, http.StatusNotFound, status(t, env.management.URL+"/login"))
	})

	t.Run("changes the log level", func(t *testing.T) {
		put := func(level string) *http.Response {
			req, err := http.NewRequest(http.MethodPut, env.management.URL+"/logging",
				strings.NewReader(`{"level":"`+level+`"}`))
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			return resp
		}
		t.Cleanup(func() { put("info") })

		assert.Equal(t, http.StatusOK, put("debug").StatusCode)
		resp, err := http.Get(env.management.URL + "/logging")
		require.NoError(t, err)
		var body struct{ Level string }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		_ = resp.Body.Close()
		assert.Equal(t, "DEBUG", body.Level)
		assert.Equal(t, http.StatusBadRequest, put("verbose").StatusCode)
	})

	t.Run("the API port doesn't serve the probes, metrics or log level", func(t *testing.T) {
		for _, path := range []string{"/health/live", "/health/ready", "/metrics", "/logging"} {
			assert.Equal(t, http.StatusNotFound, status(t, env.server.URL+path), path)
		}
	})
}

func TestStartsWhileDependenciesAreDown(t *testing.T) {
	cfg := env.cfg
	// Nothing listens on port 1.
	cfg.Database.URL = "postgres://127.0.0.1:1/todo?sslmode=disable&connect_timeout=1"
	cfg.Redis = config.Redis{Host: "127.0.0.1", Port: 1}
	cfg.OpenFGA = config.OpenFGA{APIURL: "http://127.0.0.1:1", StoreName: "todo"}
	tel, err := telemetry.NewForTest(nil)
	require.NoError(t, err)
	level := logging.NewLevel("info")
	a, err := app.New(t.Context(), cfg, tel, logging.New(io.Discard, level), level)
	require.NoError(t, err, "startup doesn't wait for Postgres, Redis or OpenFGA")
	t.Cleanup(func() { _ = a.Close(context.Background()) })

	server := httptest.NewServer(a.Handler)
	t.Cleanup(server.Close)
	management := httptest.NewServer(a.ManagementHandler)
	t.Cleanup(management.Close)
	assert.Equal(t, http.StatusOK, status(t, management.URL+"/health/live"),
		"live: an outage doesn't get the service restarted")

	resp, err := http.Get(management.URL + "/health/ready")
	require.NoError(t, err)
	var report struct {
		Details map[string]struct {
			Status string `json:"status"`
		} `json:"details"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&report))
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "not ready until they answer")
	for _, name := range []string{"postgres", "redis", "openfga"} {
		assert.Equal(t, "down", report.Details[name].Status, name)
	}

	// A validly signed cookie whose session can't be read is a server error, not "signed out".
	key, err := cfg.Authentication.SigningKey()
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodGet, server.URL+app.APIBasePath+"/todo-lists", nil)
	require.NoError(t, err)
	req.AddCookie(&http.Cookie{Name: testCookieName, Value: authn.NewSigner(key).Sign(uuid.NewString())})
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode, "a session store outage is a 500")
	assert.Equal(t, "application/problem+json", resp.Header.Get("Content-Type"))
}

func TestCORS(t *testing.T) {
	preflight := func(origin string) *http.Response {
		req, err := http.NewRequest(http.MethodOptions, env.server.URL+app.APIBasePath+"/todo-lists", nil)
		require.NoError(t, err)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", http.MethodPut)
		// Sorted and lowercase, as browsers send it.
		req.Header.Set("Access-Control-Request-Headers", "content-type,idempotency-key,if-match,x-request-id")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp
	}

	resp := preflight("http://localhost:5173")
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	assert.Equal(t, "http://localhost:5173", resp.Header.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "true", resp.Header.Get("Access-Control-Allow-Credentials"))
	assert.Equal(t, "content-type,idempotency-key,if-match,x-request-id", resp.Header.Get("Access-Control-Allow-Headers"))

	t.Run("the same host over the other scheme isn't allowed", func(t *testing.T) {
		assert.Empty(t, preflight("https://localhost:5173").Header.Get("Access-Control-Allow-Origin"))
	})

	// listsFrom GETs the todo lists as a signed-in user, from origin.
	listsFrom := func(t *testing.T, origin string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, env.server.URL+app.APIBasePath+"/todo-lists", nil)
		require.NoError(t, err)
		req.Header.Set("Cookie", newClient(t, defaultTestUser).cookie)
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp
	}

	t.Run("an allowed origin can read the ETag and request id", func(t *testing.T) {
		resp := listsFrom(t, "http://localhost:5173")
		assert.Equal(t, "http://localhost:5173", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Equal(t, "Etag, X-Request-Id", resp.Header.Get("Access-Control-Expose-Headers"))
	})

	t.Run("a disallowed origin is served without CORS headers", func(t *testing.T) {
		resp := preflight("https://evil.example")
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))

		resp = listsFrom(t, "https://evil.example")
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
	})
}
