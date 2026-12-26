//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

func TestPaging(t *testing.T) {
	// Rows created at the same instant (one transaction, a bulk import) are still paged in one order:
	// every row appears once, and ties are ordered by id.
	t.Run("rows with equal creation times page in id order", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		list := createList(t, c, "First")
		for _, name := range []string{"Second", "Third", "Fourth"} {
			createList(t, c, name)
		}
		for _, name := range []string{"a", "b", "c", "d"} {
			createTodo(t, c, list.ID, name)
		}
		for _, table := range []string{"todo_list", "todo"} {
			_, err := env.app.Pool.Exec(t.Context(), "UPDATE "+table+" SET created_at = '2026-01-01T00:00:00Z'")
			require.NoError(t, err)
		}

		for _, path := range []string{"/todo-lists", "/todos", "/todo-lists/" + list.ID + "/todos"} {
			var ids []string
			for page := 1; page <= 4; page++ {
				var got struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				url := fmt.Sprintf("%s?pageSize=1&page=%d", path, page)
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, url, nil, &got).StatusCode, url)
				require.Len(t, got.Data, 1, url)
				ids = append(ids, got.Data[0].ID)
			}
			assert.True(t, sort.StringsAreSorted(ids), "%s: ties ordered by id: %v", path, ids)
			assert.Len(t, unique(ids), 4, "%s: no row repeated or missed", path)
		}
	})

	// A page past the last is empty, however large its number: no offset is computed for it.
	t.Run("a page past the last is empty", func(t *testing.T) {
		resetDB(t)
		c := newClient(t, defaultTestUser)
		list := createList(t, c, "Only")
		createTodo(t, c, list.ID, "a")

		// The largest 32-bit page, one past the largest 32-bit unsigned page, and the largest 64-bit page.
		for _, huge := range []int64{2147483647, 4294967296, 9223372036854775807} {
			query := fmt.Sprintf("?page=%d", huge)
			want := genapi.PaginationMetadata{Page: huge, PageSize: 20, TotalPages: 1, TotalRows: 1}
			var lists genapi.ListTodoListsResponse
			require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/todo-lists"+query, nil, &lists).StatusCode, huge)
			assert.Empty(t, lists.Data, huge)
			assert.Equal(t, want, lists.Pagination, huge)

			for _, path := range []string{"/todos", "/todo-lists/" + list.ID + "/todos"} {
				var todos genapi.ListTodosResponse
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, path+query, nil, &todos).StatusCode, path, huge)
				assert.Empty(t, todos.Data, path, huge)
				assert.Equal(t, want, todos.Pagination, path, huge)
			}
		}
	})
}

func unique(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, v := range values {
		set[v] = true
	}
	return set
}
