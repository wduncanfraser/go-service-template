package authorization

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingService records DeleteAllTuplesFor calls; its other methods aren't used.
type recordingService struct {
	Service
	deleted []deleted
}

type deleted struct {
	t  ResourceType
	id uuid.UUID
}

func (s *recordingService) DeleteAllTuplesFor(_ context.Context, t ResourceType, id uuid.UUID) error {
	s.deleted = append(s.deleted, deleted{t, id})
	return nil
}

func TestDeleteTuplesPayloadIsTheModelTypeAndID(t *testing.T) {
	id := uuid.New()
	for resource, want := range map[Resource]string{
		TodoList{ID: id}:                 `{"type":"todo_list","id":"` + id.String() + `"}`,
		Todo{ID: id, ListID: uuid.New()}: `{"type":"todo","id":"` + id.String() + `"}`,
	} {
		got, err := json.Marshal(DeleteTuplesPayload(resource))
		require.NoError(t, err)
		assert.JSONEq(t, want, string(got))
	}
}

func TestDeleteTuplesJobHandlerDeletesThePayloadsTypeAndID(t *testing.T) {
	id := uuid.New()
	authz := &recordingService{}
	payload, err := json.Marshal(DeleteTuplesPayload(Todo{ID: id, ListID: uuid.New()}))
	require.NoError(t, err)

	require.NoError(t, NewDeleteTuplesJobHandler(authz).Handle(t.Context(), payload))
	assert.Equal(t, []deleted{{TypeTodo, id}}, authz.deleted)
}

func TestDeleteTuplesJobHandlerFailsOnATypeTheModelDoesNotHave(t *testing.T) {
	authz := &recordingService{}
	payload := json.RawMessage(`{"type":"widget","id":"` + uuid.NewString() + `"}`)

	require.Error(t, NewDeleteTuplesJobHandler(authz).Handle(t.Context(), payload))
	assert.Empty(t, authz.deleted)
}
