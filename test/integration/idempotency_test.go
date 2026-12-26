//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/app"
	"github.com/wduncanfraser/go-service-template/internal/core/api"
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
	"github.com/wduncanfraser/go-service-template/internal/platform/database"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
)

const groceries = `{"name":"Groceries"}`

// response is a response read whole.
type response struct {
	status int
	body   string
}

// post sends a JSON body to /api/v1<path>, with key as the Idempotency-Key unless it's nil.
func (c *client) post(path, body string, key *string) response {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodPost, env.server.URL+app.APIBasePath+path, strings.NewReader(body))
	require.NoError(c.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", c.cookie)
	if key != nil {
		req.Header.Set(idempotency.Header, *key)
	}
	resp, err := c.http.Do(req)
	require.NoError(c.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(c.t, err)
	return response{status: resp.StatusCode, body: string(raw)}
}

func (r response) listID(t *testing.T) string {
	t.Helper()
	var list genapi.TodoListResponse
	require.NoError(t, json.Unmarshal([]byte(r.body), &list), "body: %s", r.body)
	return list.ID
}

func rowCount(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, env.app.Pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

// expire makes key older than the default 24-hour TTL.
func expire(t *testing.T, key string) {
	t.Helper()
	_, err := env.app.Pool.Exec(context.Background(),
		"UPDATE idempotency_key SET created_at = now() - interval '25 hours' WHERE key = $1", key)
	require.NoError(t, err)
}

func assertKeyReused(t *testing.T, r response) {
	t.Helper()
	require.Equal(t, http.StatusUnprocessableEntity, r.status, r.body)
	var problem genapi.ProblemDetails
	require.NoError(t, json.Unmarshal([]byte(r.body), &problem))
	assert.Equal(t, api.TypeIdempotencyKeyReused, problem.Type)
	require.NotNil(t, problem.Errors)
	assert.Equal(t,
		[]genapi.ErrorItem{api.HeaderError(idempotency.Header, validation.CodeIdempotencyKeyReused)}, *problem.Errors)
}

// TestIdempotentCreate covers a create sent with an Idempotency-Key.
func TestIdempotentCreate(t *testing.T) {
	t.Run("without a key every request creates", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)

		assert.Equal(t, http.StatusCreated, c.post("/todo-lists", groceries, nil).status)
		assert.Equal(t, http.StatusCreated, c.post("/todo-lists", groceries, nil).status)
		assert.Equal(t, 2, rowCount(t, "todo_list"))
	})

	t.Run("a retry replays the first response", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		key := "key-1"
		first := c.post("/todo-lists", groceries, &key)
		require.Equal(t, http.StatusCreated, first.status, first.body)

		retry := c.post("/todo-lists", groceries, &key)

		assert.Equal(t, first, retry)
		assert.Equal(t, 1, rowCount(t, "todo_list"))
		assert.Len(t, fgaTuples(t, "todo_list:"+first.listID(t), "", ""), 1)
	})

	t.Run("a todo create replays too", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		listID := c.post("/todo-lists", groceries, nil).listID(t)
		key := "key-1"

		first := c.post("/todo-lists/"+listID+"/todos", `{"name":"Milk"}`, &key)
		retry := c.post("/todo-lists/"+listID+"/todos", `{"name":"Milk"}`, &key)

		require.Equal(t, http.StatusCreated, first.status, first.body)
		assert.Equal(t, first, retry)
		assert.Equal(t, 1, rowCount(t, "todo"))
	})

	t.Run("a key reused for another request is a 422", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		key := "key-1"
		listID := c.post("/todo-lists", groceries, &key).listID(t)

		assertKeyReused(t, c.post("/todo-lists", `{"name":"Hardware"}`, &key))
		assertKeyReused(t, c.post("/todo-lists/"+listID+"/todos", groceries, &key))
		assert.Equal(t, 1, rowCount(t, "todo_list"))
	})

	t.Run("keys are scoped to their user", func(t *testing.T) {
		resetDB(t)
		key := "key-1"

		first := newClient(t, defaultTestUser).post("/todo-lists", groceries, &key).listID(t)
		second := newClient(t, secondTestUser).post("/todo-lists", groceries, &key).listID(t)

		assert.NotEqual(t, first, second)
		assert.Equal(t, 2, rowCount(t, "todo_list"))
	})

	t.Run("a failed request is not remembered", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		gone := c.post("/todo-lists", groceries, nil).listID(t)
		listID := c.post("/todo-lists", `{"name":"Hardware"}`, nil).listID(t)
		// Only the row: its tuples stay, so the permission check passes, the key is claimed, and the insert fails.
		execSQL(t, "DELETE FROM todo_list WHERE id = '"+gone+"'")
		key := "key-1"

		assert.Equal(t, http.StatusNotFound, c.post("/todo-lists/"+gone+"/todos", `{"name":"Milk"}`, &key).status)
		assert.Equal(t, 0, rowCount(t, "idempotency_key"))
		// A remembered key would make this, another path, a reused key.
		assert.Equal(t, http.StatusCreated, c.post("/todo-lists/"+listID+"/todos", `{"name":"Milk"}`, &key).status)
		assert.Equal(t, 1, rowCount(t, "todo"))
	})

	t.Run("concurrent requests create once", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		key := "key-1"

		responses := make([]response, 2)
		var wg sync.WaitGroup
		for i := range responses {
			wg.Go(func() { responses[i] = c.post("/todo-lists", groceries, &key) })
		}
		wg.Wait()

		assert.Equal(t, http.StatusCreated, responses[0].status, responses[0].body)
		assert.Equal(t, responses[0], responses[1])
		assert.Equal(t, 1, rowCount(t, "todo_list"))
	})

	// The second request's claim blocks on the key the first transaction holds, then replays its response.
	t.Run("waits for the transaction holding the key", func(t *testing.T) {
		resetDB(t)
		keys := idempotency.NewKeys(time.Hour)
		req := &idempotency.Request[string]{
			Key:    idempotency.Key{UserID: "user", Key: "key-1", Fingerprint: "fingerprint"},
			Status: http.StatusCreated,
			Render: func(v string) any { return v },
		}
		create := func(value string, hold time.Duration) (idempotency.Outcome[string], error) {
			return database.InTx(t.Context(), env.app.Pool, func(tx pgx.Tx) (idempotency.Outcome[string], error) {
				return idempotency.Run(t.Context(), keys, tx, req, func() (string, error) {
					time.Sleep(hold)
					return value, nil
				}, plain[idempotency.Error])
			}, plain[error])
		}

		var first idempotency.Outcome[string]
		var firstErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			first, firstErr = create("first", time.Second)
		}()
		time.Sleep(200 * time.Millisecond)
		second, err := create("second", 0)
		<-done

		require.NoError(t, firstErr)
		require.NoError(t, err)
		want := &idempotency.Response{Status: http.StatusCreated, Body: []byte(`"first"`)}
		assert.Equal(t, idempotency.Outcome[string]{Value: "first", Response: want}, first)
		assert.Equal(t, idempotency.Outcome[string]{Response: want}, second)
	})

	t.Run("the key's length is validated", func(t *testing.T) {
		for name, key := range map[string]string{"empty": "", "over 255": strings.Repeat("k", 256)} {
			t.Run(name, func(t *testing.T) {
				resetDB(t)
				r := newClient(t, defaultTestUser).post("/todo-lists", groceries, &key)

				require.Equal(t, http.StatusBadRequest, r.status, r.body)
				var problem genapi.ProblemDetails
				require.NoError(t, json.Unmarshal([]byte(r.body), &problem))
				require.NotNil(t, problem.Errors)
				assert.Equal(t,
					[]genapi.ErrorItem{api.HeaderError(idempotency.Header, validation.CodeInvalidSize)}, *problem.Errors)
				assert.Zero(t, rowCount(t, "todo_list"))
			})
		}
	})
}

// TestIdempotencyKeyExpiry covers keys past IDEMPOTENCY_TTL and the purge job.
func TestIdempotencyKeyExpiry(t *testing.T) {
	t.Run("an expired key is taken over, and purged", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		old, live := "old", "live"
		first := c.post("/todo-lists", groceries, &old).listID(t)
		require.Equal(t, http.StatusCreated, c.post("/todo-lists", groceries, &live).status)
		expire(t, old)

		again := c.post("/todo-lists", groceries, &old).listID(t)
		assert.NotEqual(t, first, again)

		expire(t, old)
		// The purge job's handler, run directly: the schedule that runs it is TestRecurringJobs's subject, and it's
		// registered once per process, so a resetDB in an earlier test has deleted it.
		purge := idempotency.NewPurgeJobHandler(env.app.Pool, 24*time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, purge.Handle(t.Context(), nil))

		rows, err := env.app.Pool.Query(context.Background(), "SELECT key FROM idempotency_key")
		require.NoError(t, err)
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		assert.Equal(t, []string{"live"}, keys)
	})

	t.Run("the purge keeps a key taken over while it runs", func(t *testing.T) {
		resetDB(t)
		_, err := env.app.Pool.Exec(t.Context(),
			"INSERT INTO idempotency_key (user_id, key, fingerprint, created_at) VALUES ('user', 'key', 'old', now() - interval '25 hours')")
		require.NoError(t, err)
		purge := idempotency.NewPurgeJobHandler(env.app.Pool, 24*time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))

		// As ClaimIdempotencyKey takes over an expired key: a new fingerprint, and created_at reset.
		whileBlockedOnALock(t,
			func(tx pgx.Tx) {
				_, err := tx.Exec(t.Context(), "UPDATE idempotency_key SET fingerprint = 'new', created_at = now()")
				require.NoError(t, err)
			},
			func() error { return purge.Handle(t.Context(), nil) })

		var fingerprint string
		require.NoError(t, env.app.Pool.QueryRow(t.Context(), "SELECT fingerprint FROM idempotency_key").Scan(&fingerprint),
			"the key taken over is kept")
		assert.Equal(t, "new", fingerprint)
	})

	t.Run("the purge deletes a backlog larger than one batch", func(t *testing.T) {
		resetDB(t)
		backlog := 2*jobs.PurgeBatchSize + 500
		_, err := env.app.Pool.Exec(t.Context(),
			`INSERT INTO idempotency_key (user_id, key, fingerprint, created_at)
			 SELECT 'user', 'expired-' || n, 'f', now() - interval '25 hours' FROM generate_series(1, $1) AS n`,
			backlog)
		require.NoError(t, err)
		_, err = env.app.Pool.Exec(t.Context(),
			"INSERT INTO idempotency_key (user_id, key, fingerprint) SELECT 'user', 'live-' || n, 'f' FROM generate_series(1, 3) AS n")
		require.NoError(t, err)

		purge := idempotency.NewPurgeJobHandler(env.app.Pool, 24*time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, purge.Handle(t.Context(), nil))

		assert.Equal(t, 3, rowCount(t, "idempotency_key"), "only the live keys are left")
	})
}
