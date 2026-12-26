//go:build integration

package integration

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/google/uuid"
	fgaclient "github.com/openfga/go-sdk/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
)

func newAuthz(t *testing.T) *authorization.OpenFGAService {
	t.Helper()
	svc, err := authorization.NewOpenFGAService(env.cfg.OpenFGA, http.DefaultClient,
		noop.NewTracerProvider().Tracer(""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	return svc
}

func TestCheckDistinguishesNotFoundFromForbidden(t *testing.T) {
	ctx := context.Background()
	authz := newAuthz(t)
	list := authorization.TodoList{ID: uuid.New()}
	owner, viewer, stranger := uuid.NewString(), uuid.NewString(), uuid.NewString()
	require.NoError(t, authz.WriteTuples(ctx,
		authorization.UserRelation{UserID: owner, Relation: authorization.RelationOwner, Resource: list},
		authorization.UserRelation{UserID: viewer, Relation: authorization.RelationViewer, Resource: list},
	))

	assert.NoError(t, authz.Check(ctx, owner, authorization.CanDelete, list))
	assert.NoError(t, authz.Check(ctx, viewer, authorization.CanRead, list))

	var forbidden *authorization.ForbiddenError
	require.ErrorAs(t, authz.Check(ctx, viewer, authorization.CanWrite, list), &forbidden)
	assert.Equal(t, authorization.CanWrite, forbidden.Permission)

	assert.IsType(t, &authorization.NotFoundError{}, authz.Check(ctx, stranger, authorization.CanWrite, list))
	assert.IsType(t, &authorization.NotFoundError{}, authz.Check(ctx, stranger, authorization.CanRead, list))

	todo := authorization.Todo{ID: uuid.New(), ListID: list.ID}
	require.NoError(t, authz.WriteTuples(ctx, authorization.ResourceRelation{
		Child: todo, Relation: authorization.RelationParentList, Parent: list,
	}))
	assert.NoError(t, authz.Check(ctx, viewer, authorization.CanRead, todo), "todos inherit from their list")

	ids, err := authz.ListResourceIDs(ctx, viewer, authorization.CanRead, authorization.TypeTodoList)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{list.ID}, ids)
}

func TestDeleteTuples(t *testing.T) {
	// shared writes a list owned by one user and viewed by another, with one todo, and returns them.
	shared := func(t *testing.T) (*authorization.OpenFGAService, authorization.TodoList, string, string, authorization.Tuple) {
		t.Helper()
		authz := newAuthz(t)
		list := authorization.TodoList{ID: uuid.New()}
		owner, viewer := uuid.NewString(), uuid.NewString()
		link := authorization.ResourceRelation{
			Child: authorization.Todo{ID: uuid.New(), ListID: list.ID}, Relation: authorization.RelationParentList, Parent: list,
		}
		require.NoError(t, authz.WriteTuples(t.Context(),
			authorization.UserRelation{UserID: owner, Relation: authorization.RelationOwner, Resource: list},
			authorization.UserRelation{UserID: viewer, Relation: authorization.RelationViewer, Resource: list},
			link,
		))
		return authz, list, owner, viewer, link
	}

	t.Run("deletes exactly the tuples given", func(t *testing.T) {
		authz, list, owner, viewer, link := shared(t)
		require.NoError(t, authz.DeleteTuples(t.Context(),
			authorization.UserRelation{UserID: viewer, Relation: authorization.RelationViewer, Resource: list}, link))

		assert.IsType(t, &authorization.NotFoundError{}, authz.Check(t.Context(), viewer, authorization.CanRead, list))
		assert.NoError(t, authz.Check(t.Context(), owner, authorization.CanDelete, list), "the owner's tuple stays")
		assert.Empty(t, fgaTuples(t, "todo:", "todo_list:"+list.ID.String(), "parent_list"))
	})

	t.Run("deletes all or nothing: a tuple that doesn't exist fails the whole write", func(t *testing.T) {
		authz, list, _, viewer, _ := shared(t)
		err := authz.DeleteTuples(t.Context(),
			authorization.UserRelation{UserID: viewer, Relation: authorization.RelationViewer, Resource: list},
			authorization.UserRelation{UserID: uuid.NewString(), Relation: authorization.RelationEditor, Resource: list})
		require.ErrorIs(t, err, authorization.ErrWriteFailed)
		assert.NoError(t, authz.Check(t.Context(), viewer, authorization.CanRead, list), "the viewer's tuple stays")
	})
}

// TestDeleteAllTuplesForChunks deletes more tuples than one OpenFGA write accepts, which exercises
// the chunked, non-transactional path and its per-chunk failure check.
func TestDeleteAllTuplesForChunks(t *testing.T) {
	ctx := context.Background()
	authz := newAuthz(t)
	list := authorization.TodoList{ID: uuid.New()}
	require.NoError(t, authz.WriteTuples(ctx,
		authorization.UserRelation{UserID: uuid.NewString(), Relation: authorization.RelationOwner, Resource: list}))

	const children = 150
	for batch := 0; batch < children; batch += 50 {
		links := make([]authorization.Tuple, 50)
		for i := range links {
			links[i] = authorization.ResourceRelation{
				Child: authorization.Todo{ID: uuid.New(), ListID: list.ID}, Relation: authorization.RelationParentList, Parent: list,
			}
		}
		require.NoError(t, authz.WriteTuples(ctx, links...))
	}
	require.Len(t, fgaTuples(t, "todo:", "todo_list:"+list.ID.String(), "parent_list"), children)

	require.NoError(t, authz.DeleteAllTuplesFor(ctx, authorization.TypeTodoList, list.ID))
	assert.Empty(t, fgaTuples(t, "todo:", "todo_list:"+list.ID.String(), "parent_list"))
	assert.Empty(t, fgaTuples(t, "todo_list:"+list.ID.String(), "", ""))

	require.NoError(t, authz.DeleteAllTuplesFor(ctx, authorization.TypeTodoList, list.ID), "idempotent")
}

func TestStoreNameSharedByTwoStoresIsRefused(t *testing.T) {
	ctx := context.Background()
	client, err := fgaclient.NewSdkClient(&fgaclient.ClientConfiguration{ApiUrl: env.cfg.OpenFGA.APIURL})
	require.NoError(t, err)
	name := "duplicate-" + uuid.NewString()
	for range 2 {
		_, err := client.CreateStore(ctx).Body(fgaclient.ClientCreateStoreRequest{Name: name}).Execute()
		require.NoError(t, err)
	}
	service := func(storeID string) *authorization.OpenFGAService {
		cfg := env.cfg.OpenFGA
		cfg.StoreName, cfg.StoreID = name, storeID
		svc, err := authorization.NewOpenFGAService(cfg, http.DefaultClient,
			noop.NewTracerProvider().Tracer(""), slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, err)
		return svc
	}

	err = service("").Ping(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "2 openfga stores are named")
	// An explicit store id is used whatever the name.
	storeID, err := env.fga.GetStoreId()
	require.NoError(t, err)
	require.NoError(t, service(storeID).Ping(ctx))
}
