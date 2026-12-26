package authorization

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// Service checks permissions and manages relationship tuples.
type Service interface {
	// Check verifies userID has permission on resource. It returns nil if allowed, or a CheckError:
	//   - *NotFoundError if the user has no access to the resource at all (maps to 404);
	//   - *ForbiddenError if the user can read the resource but lacks this permission (403);
	//   - *CheckFailedError if the check itself failed. That is an infrastructure or configuration
	//     failure, never "no access".
	Check(ctx context.Context, userID string, permission Permission, resource Resource) CheckError

	// ListResourceIDs lists every resource of resourceType that userID has permission on, including
	// resources shared with them, not just ones they created. An empty result is not an error.
	// Returns an error wrapping ErrCheckFailed if the query fails.
	ListResourceIDs(
		ctx context.Context, userID string, permission Permission, resourceType ResourceType,
	) ([]uuid.UUID, error)

	// WriteTuples writes relationship tuples. Returns an error wrapping ErrWriteFailed on failure.
	WriteTuples(ctx context.Context, tuples ...Tuple) error

	// DeleteTuples deletes relationship tuples. Returns an error wrapping ErrWriteFailed on failure.
	DeleteTuples(ctx context.Context, tuples ...Tuple) error

	// DeleteAllTuplesFor deletes every tuple the resource of type t with id participates in: relations
	// held directly on it (owner/editor/viewer) and structural links pointing at it (its children's
	// parent_list). It takes a type and id rather than a Resource, since that's all a deletion needs.
	// Call it when a resource is destroyed so nothing is orphaned. Idempotent.
	//
	// Ordering guarantee: links pointing at the resource are removed before the relations held on
	// it, so if deletion fails partway the resource's own grants go last.
	//
	// Services don't call it in a request: they enqueue a DeleteTuplesKind job with the row delete,
	// which calls it after commit and retries it until it succeeds.
	//
	// Whether the operation is atomic is implementation-defined. Returns an error wrapping
	// ErrWriteFailed on failure.
	DeleteAllTuplesFor(ctx context.Context, t ResourceType, id uuid.UUID) error
}

// Errors wrapped by the methods other than Check, which can only fail one way. Match them with errors.Is.
var (
	ErrCheckFailed = errors.New("authorization check failed")
	ErrWriteFailed = errors.New("authorization write failed")
)

// CheckError is every way Check denies or fails. The set is closed (sealed) by the unexported method, and
// gochecksumtype checks that a type switch over it covers every case.
//
//sumtype:decl
type CheckError interface {
	error
	checkError()
}

// NotFoundError means the user has no access to the resource at all, so it's reported as not existing.
type NotFoundError struct{}

func (*NotFoundError) Error() string { return "resource not found" }

// ForbiddenError means the user can see the resource but lacks Permission on it.
type ForbiddenError struct {
	Resource   Resource
	Permission Permission
}

func (e *ForbiddenError) Error() string {
	return fmt.Sprintf("forbidden: missing %q on %v", e.Permission.Relation(), e.Resource.ResourceID())
}

// CheckFailedError means the check itself failed: the backend is down or misconfigured. Its cause wraps
// ErrCheckFailed.
type CheckFailedError struct{ Cause error }

func (e *CheckFailedError) Error() string { return e.Cause.Error() }
func (e *CheckFailedError) Unwrap() error { return e.Cause }

func (*NotFoundError) checkError()    {}
func (*ForbiddenError) checkError()   {}
func (*CheckFailedError) checkError() {}
