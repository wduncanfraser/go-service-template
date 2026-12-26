package authorization

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	openfga "github.com/openfga/go-sdk"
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
// The store id and latest authorization model id are resolved on first use rather than at startup, so
// the service starts while OpenFGA is down or not yet provisioned; /health/ready reports it unready until
// they resolve (see Ping). A failed resolution fails that call and is retried by the next one. Once
// resolved they're kept, so requests never re-resolve them: a new model version takes effect at the
// next start.
type OpenFGAService struct {
	client  *fgaclient.OpenFgaClient
	cfg     config.OpenFGA
	resolve sync.Mutex
	pinned  atomic.Pointer[pinnedModel]
	tracer  trace.Tracer
	logger  *slog.Logger
}

var _ Service = (*OpenFGAService)(nil)

// NewOpenFGAService returns the service without contacting OpenFGA. httpClient should be the shared
// instrumented client: its transport emits a span per OpenFGA HTTP call, nested under the logical
// spans this service creates.
func NewOpenFGAService(
	cfg config.OpenFGA, httpClient *http.Client, tracer trace.Tracer, logger *slog.Logger,
) (*OpenFGAService, error) {
	// No retries: a call is bounded by the HTTP client's one timeout. A failed call fails the request, and a job
	// retries through the queue.
	client, err := fgaclient.NewSdkClient(&fgaclient.ClientConfiguration{
		ApiUrl: cfg.APIURL, HTTPClient: httpClient, RetryParams: &openfga.RetryParams{MaxRetry: 0, MinWaitInMs: 1},
	})
	if err != nil {
		return nil, fmt.Errorf("create openfga client: %w", err)
	}
	return &OpenFGAService{client: client, cfg: cfg, tracer: tracer, logger: logger}, nil
}

// Ping returns nil if OpenFGA answers with the store and model resolved, resolving them first if
// they aren't yet. It backs the openfga health check.
func (s *OpenFGAService) Ping(ctx context.Context) error {
	if _, err := s.model(ctx); err != nil {
		return err
	}
	if _, err := s.client.ReadLatestAuthorizationModel(ctx).Execute(); err != nil {
		return fmt.Errorf("read latest openfga authorization model: %w", err)
	}
	return nil
}

// pinnedModel is the pinned authorization model's id, and the childLinks it declares, keyed by the type they point
// at.
type pinnedModel struct {
	id         string
	childLinks map[string][]childLink
}

// model returns the pinned authorization model id, resolving the store and model on first use. Every
// call that addresses the store goes through it, since resolving is what sets the client's store.
func (s *OpenFGAService) model(ctx context.Context) (*string, error) {
	pinned, err := s.pinnedModel(ctx)
	if err != nil {
		return nil, err
	}
	return &pinned.id, nil
}

// pinnedModel returns the pinned model, resolving the store and model on first use.
func (s *OpenFGAService) pinnedModel(ctx context.Context) (*pinnedModel, error) {
	if pinned := s.pinned.Load(); pinned != nil {
		return pinned, nil
	}
	s.resolve.Lock()
	defer s.resolve.Unlock()
	if pinned := s.pinned.Load(); pinned != nil {
		return pinned, nil
	}
	storeID := s.cfg.StoreID
	if storeID == "" {
		// Store names are not unique; name resolution is a dev/test convenience. See config.OpenFGA.
		var err error
		if storeID, err = findStoreID(ctx, s.client, s.cfg.StoreName); err != nil {
			return nil, err
		}
	}
	if err := s.client.SetStoreId(storeID); err != nil {
		return nil, fmt.Errorf("set openfga store id: %w", err)
	}
	model, err := s.client.ReadLatestAuthorizationModel(ctx).Execute()
	if err != nil {
		return nil, fmt.Errorf("read latest openfga authorization model: %w", err)
	}
	if model.AuthorizationModel == nil {
		return nil, fmt.Errorf("openfga store %q has no authorization model; run provisioning", s.cfg.StoreName)
	}
	pinned := &pinnedModel{
		id: model.AuthorizationModel.GetId(), childLinks: childLinks(*model.AuthorizationModel),
	}
	s.pinned.Store(pinned)
	return pinned, nil
}

func findStoreID(ctx context.Context, client *fgaclient.OpenFgaClient, name string) (string, error) {
	stores, err := client.ListStores(ctx).Options(fgaclient.ClientListStoresOptions{Name: &name}).Execute()
	if err != nil {
		return "", fmt.Errorf("list openfga stores: %w", err)
	}
	var ids []string
	for _, s := range stores.GetStores() {
		if s.GetName() == name {
			ids = append(ids, s.GetId())
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("openfga store %q not found; run provisioning", name)
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("%d openfga stores are named %q; set OPENFGA_STOREID to choose one", len(ids), name)
	}
}

// Check implements Service. A denied permission is followed by a can_read check, to tell "no access
// at all" (*NotFoundError) from "can see it, can't do this" (*ForbiddenError).
func (s *OpenFGAService) Check(
	ctx context.Context, userID string, permission Permission, resource Resource,
) CheckError {
	obj := fgaObject(resource)
	ctx, span := s.startSpan(ctx, "openfga.check", attribute.String("openfga.object", obj),
		attribute.String("openfga.relation", permission.Relation()))
	defer span.End()

	err := s.check(ctx, userID, permission, resource)
	if err != nil {
		s.record(ctx, span, err)
	}
	return err
}

func (s *OpenFGAService) check(
	ctx context.Context, userID string, permission Permission, resource Resource,
) CheckError {
	allowed, err := s.allowed(ctx, userID, permission, resource)
	switch {
	case err != nil:
		return &CheckFailedError{Cause: err}
	case allowed:
		return nil
	case permission.Relation() == CanRead.Relation():
		// The denied permission was itself "can read": nothing more to learn, no access at all.
		return &NotFoundError{}
	}

	canRead, err := s.allowed(ctx, userID, CanRead, resource)
	switch {
	case err != nil:
		return &CheckFailedError{Cause: err}
	case canRead:
		return &ForbiddenError{Resource: resource, Permission: permission}
	default:
		return &NotFoundError{}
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
	modelID, err := s.model(ctx)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrCheckFailed, err)
	}
	resp, err := s.client.Check(ctx).
		Body(fgaclient.ClientCheckRequest{
			User:     "user:" + userID,
			Relation: permission.Relation(),
			Object:   fgaObject(resource),
		}).
		Options(fgaclient.ClientCheckOptions{AuthorizationModelId: modelID}).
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
	ctx, span := s.startSpan(ctx, "openfga.listObjects", attribute.String("openfga.type", resourceType.ModelName()),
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
	modelID, err := s.model(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCheckFailed, err)
	}
	resp, err := s.client.ListObjects(ctx).
		Body(fgaclient.ClientListObjectsRequest{
			User:     "user:" + userID,
			Relation: permission.Relation(),
			Type:     resourceType.ModelName(),
		}).
		Options(fgaclient.ClientListObjectsOptions{AuthorizationModelId: modelID}).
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
	modelID, err := s.model(ctx)
	if err != nil {
		return s.finish(ctx, span, fmt.Errorf("%w: %w", ErrWriteFailed, err))
	}
	_, err = s.client.Write(ctx).
		Body(fgaclient.ClientWriteRequest{Writes: keys}).
		Options(fgaclient.ClientWriteOptions{AuthorizationModelId: modelID}).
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
	modelID, err := s.model(ctx)
	if err != nil {
		return s.finish(ctx, span, fmt.Errorf("%w: %w", ErrWriteFailed, err))
	}
	_, err = s.client.Write(ctx).
		Body(fgaclient.ClientWriteRequest{Deletes: keys}).
		Options(fgaclient.ClientWriteOptions{AuthorizationModelId: modelID}).
		Execute()
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrWriteFailed, err)
	}
	return s.finish(ctx, span, err)
}

// DeleteAllTuplesFor implements Service.
//
// Not atomic: it enumerates with Read, then deletes in chunks of maxTuplesPerWrite. A failure after
// some chunks succeeded leaves the resource half-cleaned until it's retried; it's idempotent, and the
// DeleteTuplesKind job retries it.
func (s *OpenFGAService) DeleteAllTuplesFor(ctx context.Context, t ResourceType, id uuid.UUID) error {
	object := t.ModelName() + ":" + id.String()
	ctx, span := s.startSpan(ctx, "openfga.deleteAllTuplesFor", attribute.String("openfga.object", object))
	defer span.End()

	err := s.deleteAllTuplesFor(ctx, t, object)
	return s.finish(ctx, span, err)
}

func (s *OpenFGAService) deleteAllTuplesFor(ctx context.Context, t ResourceType, object string) error {
	// Resolves the store the reads below are addressed to, and the model's links.
	pinned, err := s.pinnedModel(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWriteFailed, err)
	}
	// Phase 1: links pointing AT the resource from other resources (e.g. its todos' parent_list),
	// derived from the model. This is the large, possibly multi-chunk set, and none of it grants anyone
	// access to the resource itself.
	for _, link := range pinned.childLinks[t.ModelName()] {
		q := readQuery{object: link.objectType + ":", user: link.user(object), relation: link.relation}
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
	keys, err := s.readAllKeys(ctx, readQuery{object: object})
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
	modelID, err := s.model(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWriteFailed, err)
	}
	resp, err := s.client.Write(ctx).
		Body(fgaclient.ClientWriteRequest{Deletes: keys}).
		Options(fgaclient.ClientWriteOptions{
			AuthorizationModelId: modelID,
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

// finish records err (see record) and returns it.
func (s *OpenFGAService) finish(ctx context.Context, span trace.Span, err error) error {
	s.record(ctx, span, err)
	return err
}

// record records infrastructure failures on the span and logs them. *NotFoundError and *ForbiddenError
// are normal permission outcomes, not errors, and neither is a call stopped because the client went away.
func (s *OpenFGAService) record(ctx context.Context, span trace.Span, err error) {
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return
	}
	if errors.Is(err, ErrCheckFailed) || errors.Is(err, ErrWriteFailed) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "openfga request failed")
		s.logger.ErrorContext(ctx, "openfga request failed", slog.Any("error", err))
	}
}

func fgaObject(r Resource) string {
	return r.ResourceType().ModelName() + ":" + r.ResourceID().String()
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
