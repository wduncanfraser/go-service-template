package authorization

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	fgaclient "github.com/openfga/go-sdk/client"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/wduncanfraser/go-service-template/internal/config"
)

// maxTuplesPerWrite is OpenFGA's default cap on tuples per Write request (OPENFGA_MAX_TUPLES_PER_WRITE).
// Bulk cleanup can exceed it, so DeleteAllTuplesFor deletes in chunks of this size.
const maxTuplesPerWrite = 100

// OpenFGAService implements Service against an OpenFGA store. Check evaluates the requested
// relation (can_read/can_write/can_delete) as computed by fga/authorization-model.fga from the tuples
// written by WriteTuples/DeleteTuples.
//
// The store id and latest authorization model id are resolved once, in NewOpenFGAService, so
// requests never re-resolve them.
type OpenFGAService struct {
	client  *fgaclient.OpenFgaClient
	modelID string
	tracer  trace.Tracer
	logger  *slog.Logger
}

var _ Service = (*OpenFGAService)(nil)

// NewOpenFGAService resolves the store and model and returns a ready service. httpClient should be
// the shared instrumented client: its transport emits a span per OpenFGA HTTP call, nested under the
// logical spans this service creates.
func NewOpenFGAService(
	ctx context.Context,
	cfg config.OpenFGA,
	httpClient *http.Client,
	tracer trace.Tracer,
	logger *slog.Logger,
) (*OpenFGAService, error) {
	client, err := fgaclient.NewSdkClient(&fgaclient.ClientConfiguration{ApiUrl: cfg.APIURL, HTTPClient: httpClient})
	if err != nil {
		return nil, fmt.Errorf("create openfga client: %w", err)
	}

	storeID := cfg.StoreID
	if storeID == "" {
		// Store names are not unique; name resolution is a dev/test convenience. See config.OpenFGA.
		if storeID, err = findStoreID(ctx, client, cfg.StoreName); err != nil {
			return nil, err
		}
	}
	if err := client.SetStoreId(storeID); err != nil {
		return nil, fmt.Errorf("set openfga store id: %w", err)
	}

	model, err := client.ReadLatestAuthorizationModel(ctx).Execute()
	if err != nil {
		return nil, fmt.Errorf("read latest openfga authorization model: %w", err)
	}
	if model.AuthorizationModel == nil {
		return nil, fmt.Errorf("openfga store %q has no authorization model; run provisioning first", cfg.StoreName)
	}

	return &OpenFGAService{client: client, modelID: model.AuthorizationModel.GetId(), tracer: tracer, logger: logger}, nil
}

func findStoreID(ctx context.Context, client *fgaclient.OpenFgaClient, name string) (string, error) {
	stores, err := client.ListStores(ctx).Options(fgaclient.ClientListStoresOptions{Name: &name}).Execute()
	if err != nil {
		return "", fmt.Errorf("list openfga stores: %w", err)
	}
	for _, s := range stores.GetStores() {
		if s.GetName() == name {
			return s.GetId(), nil
		}
	}
	return "", fmt.Errorf("openfga store %q not found; run provisioning before starting the app", name)
}

// Check implements Service. A denied permission is followed by a can_read check, to tell "no access
// at all" (ErrNotFound) from "can see it, can't do this" (*ForbiddenError).
func (s *OpenFGAService) Check(ctx context.Context, userID string, permission Permission, resource Resource) error {
	obj := fgaObject(resource)
	ctx, span := s.startSpan(ctx, "openfga.check", attribute.String("openfga.object", obj),
		attribute.String("openfga.relation", permission.Relation()))
	defer span.End()

	err := s.check(ctx, userID, permission, resource)
	return s.finish(ctx, span, err)
}

func (s *OpenFGAService) check(ctx context.Context, userID string, permission Permission, resource Resource) error {
	allowed, err := s.allowed(ctx, userID, permission, resource)
	switch {
	case err != nil:
		return err
	case allowed:
		return nil
	case permission.Relation() == CanRead.Relation():
		// The denied permission was itself "can read": nothing more to learn, no access at all.
		return ErrNotFound
	}

	canRead, err := s.allowed(ctx, userID, CanRead, resource)
	switch {
	case err != nil:
		return err
	case canRead:
		return &ForbiddenError{Resource: resource, Permission: permission}
	default:
		return ErrNotFound
	}
}

// allowed runs a single OpenFGA Check.
//
// `user:<userID>` here and in tupleKey trusts userID to be a valid OpenFGA object id (no
// whitespace, ':' or '#'). It is the OAuth subject, a Discord snowflake, so it is safe; a provider
// with richer subjects needs encoding before this point or OpenFGA rejects the tuples.
func (s *OpenFGAService) allowed(
	ctx context.Context, userID string, permission Permission, resource Resource,
) (bool, error) {
	resp, err := s.client.Check(ctx).
		Body(fgaclient.ClientCheckRequest{
			User:     "user:" + userID,
			Relation: permission.Relation(),
			Object:   fgaObject(resource),
		}).
		Options(fgaclient.ClientCheckOptions{AuthorizationModelId: &s.modelID}).
		Execute()
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrCheckFailed, err)
	}
	return resp.GetAllowed(), nil
}

// ListResourceIDs implements Service using OpenFGA's ListObjects.
//
// ListObjects returns a server-capped result set (1000 objects by default), which is fine at this
// template's scale but not how a production service should list resources once a user can reach a
// large set. A production implementation should keep its own "who can see what" index (e.g. a join
// table) in sync from OpenFGA's tuple-change feed (/changes) and intersect it with the normal query,
// instead of calling ListObjects per request.
func (s *OpenFGAService) ListResourceIDs(
	ctx context.Context,
	userID string,
	permission Permission,
	resourceType ResourceType,
) ([]uuid.UUID, error) {
	ctx, span := s.startSpan(ctx, "openfga.listObjects", attribute.String("openfga.type", fgaType(resourceType)),
		attribute.String("openfga.relation", permission.Relation()))
	defer span.End()

	ids, err := s.listResourceIDs(ctx, userID, permission, resourceType)
	return ids, s.finish(ctx, span, err)
}

func (s *OpenFGAService) listResourceIDs(
	ctx context.Context,
	userID string,
	permission Permission,
	resourceType ResourceType,
) ([]uuid.UUID, error) {
	resp, err := s.client.ListObjects(ctx).
		Body(fgaclient.ClientListObjectsRequest{
			User:     "user:" + userID,
			Relation: permission.Relation(),
			Type:     fgaType(resourceType),
		}).
		Options(fgaclient.ClientListObjectsOptions{AuthorizationModelId: &s.modelID}).
		Execute()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCheckFailed, err)
	}
	objects := resp.GetObjects()
	ids := make([]uuid.UUID, 0, len(objects))
	for _, obj := range objects {
		_, rawID, _ := strings.Cut(obj, ":")
		id, err := uuid.Parse(rawID)
		if err != nil {
			return nil, fmt.Errorf("%w: unexpected object id %q: %w", ErrCheckFailed, obj, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// WriteTuples implements Service. All tuples are written in one OpenFGA transaction.
func (s *OpenFGAService) WriteTuples(ctx context.Context, tuples ...Tuple) error {
	ctx, span := s.startSpan(ctx, "openfga.writeTuples")
	defer span.End()

	keys := make([]fgaclient.ClientTupleKey, len(tuples))
	for i, t := range tuples {
		keys[i] = tupleKey(t)
	}
	_, err := s.client.Write(ctx).
		Body(fgaclient.ClientWriteRequest{Writes: keys}).
		Options(fgaclient.ClientWriteOptions{AuthorizationModelId: &s.modelID}).
		Execute()
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrWriteFailed, err)
	}
	return s.finish(ctx, span, err)
}

// DeleteTuples implements Service. All tuples are deleted in one OpenFGA transaction.
func (s *OpenFGAService) DeleteTuples(ctx context.Context, tuples ...Tuple) error {
	ctx, span := s.startSpan(ctx, "openfga.deleteTuples")
	defer span.End()

	keys := make([]fgaclient.ClientTupleKeyWithoutCondition, len(tuples))
	for i, t := range tuples {
		k := tupleKey(t)
		keys[i] = fgaclient.ClientTupleKeyWithoutCondition{User: k.User, Relation: k.Relation, Object: k.Object}
	}
	_, err := s.client.Write(ctx).
		Body(fgaclient.ClientWriteRequest{Deletes: keys}).
		Options(fgaclient.ClientWriteOptions{AuthorizationModelId: &s.modelID}).
		Execute()
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrWriteFailed, err)
	}
	return s.finish(ctx, span, err)
}

// DeleteAllTuplesFor implements Service.
//
// Not atomic: it enumerates with Read, then deletes in chunks of maxTuplesPerWrite. Services run it
// alongside the row delete, but Postgres and OpenFGA are separate systems: a total OpenFGA failure
// rolls the row delete back, while a failure after some chunks succeeded can leave the resource
// half-cleaned until the (idempotent) delete is retried.
func (s *OpenFGAService) DeleteAllTuplesFor(ctx context.Context, resource Resource) error {
	ctx, span := s.startSpan(ctx, "openfga.deleteAllTuplesFor", attribute.String("openfga.object", fgaObject(resource)))
	defer span.End()

	err := s.deleteAllTuplesFor(ctx, resource)
	return s.finish(ctx, span, err)
}

func (s *OpenFGAService) deleteAllTuplesFor(ctx context.Context, resource Resource) error {
	// Phase 1: structural links pointing AT the resource (its children's parent links). This is the
	// large, possibly multi-chunk set, and none of it grants anyone access to the resource itself.
	for _, q := range structuralReadQueries(resource) {
		keys, err := s.readAllKeys(ctx, q)
		if err != nil {
			return err
		}
		if err := s.deleteKeysChunked(ctx, keys); err != nil {
			return err
		}
	}
	// Phase 2: relations held directly ON the resource (owner/editor/viewer). Reached only if phase 1
	// fully succeeded, so a partial failure never strips the caller's own grant first.
	keys, err := s.readAllKeys(ctx, readQuery{object: fgaObject(resource)})
	if err != nil {
		return err
	}
	return s.deleteKeysChunked(ctx, keys)
}

// readQuery is one OpenFGA Read filter: an object (full, or type-only like "todo:") with optional
// user and relation.
type readQuery struct {
	object   string
	user     string
	relation string
}

func structuralReadQueries(resource Resource) []readQuery {
	switch resource.(type) {
	case TodoList:
		return []readQuery{{object: "todo:", user: fgaObject(resource), relation: RelationParentList}}
	case Todo:
		return nil
	default:
		panic(fmt.Sprintf("authorization: unhandled resource %T", resource))
	}
}

func (s *OpenFGAService) readAllKeys(
	ctx context.Context, q readQuery,
) ([]fgaclient.ClientTupleKeyWithoutCondition, error) {
	req := fgaclient.ClientReadRequest{Object: &q.object}
	if q.user != "" {
		req.User = &q.user
	}
	if q.relation != "" {
		req.Relation = &q.relation
	}

	var keys []fgaclient.ClientTupleKeyWithoutCondition
	var token *string
	for {
		resp, err := s.client.Read(ctx).Body(req).Options(fgaclient.ClientReadOptions{ContinuationToken: token}).Execute()
		if err != nil {
			return nil, fmt.Errorf("%w: read tuples: %w", ErrWriteFailed, err)
		}
		for _, t := range resp.GetTuples() {
			k := t.GetKey()
			keys = append(keys, fgaclient.ClientTupleKeyWithoutCondition{User: k.User, Relation: k.Relation, Object: k.Object})
		}
		next := resp.GetContinuationToken()
		if next == "" {
			return keys, nil
		}
		token = &next
	}
}

// deleteKeysChunked deletes keys non-transactionally in chunks, ignoring already-missing tuples so a
// retry after a partial failure converges.
func (s *OpenFGAService) deleteKeysChunked(ctx context.Context, keys []fgaclient.ClientTupleKeyWithoutCondition) error {
	if len(keys) == 0 {
		return nil
	}
	resp, err := s.client.Write(ctx).
		Body(fgaclient.ClientWriteRequest{Deletes: keys}).
		Options(fgaclient.ClientWriteOptions{
			AuthorizationModelId: &s.modelID,
			Transaction:          &fgaclient.TransactionOptions{Disable: true, MaxPerChunk: maxTuplesPerWrite},
			Conflict: fgaclient.ClientWriteConflictOptions{
				OnMissingDeletes: fgaclient.CLIENT_WRITE_REQUEST_ON_MISSING_DELETES_IGNORE,
			},
		}).
		Execute()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWriteFailed, err)
	}
	// In non-transactional mode the SDK reports a failed chunk per tuple, not as the returned error.
	for _, d := range resp.Deletes {
		if d.Status == fgaclient.FAILURE {
			return fmt.Errorf("%w: delete %s#%s@%s: %w", ErrWriteFailed, d.TupleKey.Object, d.TupleKey.Relation,
				d.TupleKey.User, d.Error)
		}
	}
	return nil
}

func (s *OpenFGAService) startSpan(
	ctx context.Context, name string, attrs ...attribute.KeyValue,
) (context.Context, trace.Span) {
	attrs = append(attrs, attribute.String("rpc.system", "openfga"))
	return s.tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

// finish records infrastructure failures on the span and logs them. ErrNotFound and *ForbiddenError
// are normal permission outcomes, not errors.
func (s *OpenFGAService) finish(ctx context.Context, span trace.Span, err error) error {
	if errors.Is(err, ErrCheckFailed) || errors.Is(err, ErrWriteFailed) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "openfga request failed")
		s.logger.ErrorContext(ctx, "openfga request failed", slog.Any("error", err))
	}
	return err
}

func fgaType(t ResourceType) string {
	switch t {
	case TypeTodoList:
		return "todo_list"
	case TypeTodo:
		return "todo"
	default:
		panic(fmt.Sprintf("authorization: unhandled resource type %d", t))
	}
}

func fgaObject(r Resource) string {
	return fgaType(r.ResourceType()) + ":" + r.ResourceID().String()
}

// tupleKey maps a Tuple to an OpenFGA key.
//
// ResourceRelation is not symmetric with UserRelation: parent_list is a relation defined ON
// `type todo` pointing to a todo_list, so the FGA object is the child (todo) and the FGA user is the
// parent (todo_list): todo:<child>#parent_list@todo_list:<parent>. Swapping them produces a tuple the
// model rejects.
func tupleKey(t Tuple) fgaclient.ClientTupleKey {
	switch t := t.(type) {
	case UserRelation:
		return fgaclient.ClientTupleKey{User: "user:" + t.UserID, Relation: t.Relation, Object: fgaObject(t.Resource)}
	case ResourceRelation:
		return fgaclient.ClientTupleKey{User: fgaObject(t.Parent), Relation: t.Relation, Object: fgaObject(t.Child)}
	default:
		panic(fmt.Sprintf("authorization: unhandled tuple %T", t))
	}
}
