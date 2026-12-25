package authorization

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/wduncanfraser/go-service-template/internal/platform/jobs"
)

// DeleteTuplesKind is the job that deletes every tuple involving a destroyed resource (DeleteAllTuplesFor).
// Services enqueue it in the transaction that deletes the row, so the row and its cleanup commit together, and
// the OpenFGA calls run after commit, retried until they succeed. Until then the leftover tuples are harmless:
// listings only return resources whose rows exist, and a request for a deleted one passes its check but finds no
// row, so it's a 404 (adding a todo to a deleted list fails on the list's foreign key, also a 404).
//
// It has 100 attempts: with the one-hour backoff cap, it keeps retrying for about 2–4 days, so it outlasts a long
// OpenFGA outage. It's idempotent and cheap, so retrying costs little.
var DeleteTuplesKind = jobs.Kind{Name: "authorization.delete_tuples", MaxAttempts: 100}

// deleteTuplesPayload is {"type":"<type>","id":"<uuid>"}: the resource's type, as named in the authorization
// model, and its id. That's all a deletion needs, so it's the same for every resource type.
type deleteTuplesPayload struct {
	Type string    `json:"type"`
	ID   uuid.UUID `json:"id"`
}

// DeleteTuplesPayload is the payload of a DeleteTuplesKind job for resource.
func DeleteTuplesPayload(resource Resource) any {
	return deleteTuplesPayload{Type: resource.ResourceType().ModelName(), ID: resource.ResourceID()}
}

// DeleteTuplesJobHandler runs DeleteTuplesKind jobs.
type DeleteTuplesJobHandler struct{ authz Service }

// NewDeleteTuplesJobHandler returns the handler.
func NewDeleteTuplesJobHandler(authz Service) *DeleteTuplesJobHandler {
	return &DeleteTuplesJobHandler{authz: authz}
}

// Kind implements jobs.Handler.
func (h *DeleteTuplesJobHandler) Kind() jobs.Kind { return DeleteTuplesKind }

// Interval implements jobs.Handler: the job is enqueued, not recurring.
func (h *DeleteTuplesJobHandler) Interval() time.Duration { return 0 }

// Handle implements jobs.Handler.
func (h *DeleteTuplesJobHandler) Handle(ctx context.Context, payload json.RawMessage) error {
	var p deleteTuplesPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return fmt.Errorf("decode payload: %w", err)
	}
	t, ok := ResourceTypeNamed(p.Type)
	if !ok {
		return fmt.Errorf("unknown resource type %q", p.Type)
	}
	return h.authz.DeleteAllTuplesFor(ctx, t, p.ID)
}
