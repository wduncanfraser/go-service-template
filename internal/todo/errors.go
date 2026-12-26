package todo

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/wduncanfraser/go-service-template/internal/core/authorization"
	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/repository"
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	"github.com/wduncanfraser/go-service-template/internal/platform/idempotency"
)

// Error is every way a Service method fails. The set is closed (sealed) by the unexported method, and
// gochecksumtype checks that a type switch over it covers every case.
//
//sumtype:decl
type Error interface {
	error
	serviceError()
}

// NotFoundError means the todo doesn't exist in that list, or the user can't see it.
type NotFoundError struct{ ID uuid.UUID }

func (e *NotFoundError) Error() string { return fmt.Sprintf("todo %s not found", e.ID) }

// ListNotFoundError means the parent list doesn't exist, or the user can't see it.
type ListNotFoundError struct{ ID uuid.UUID }

func (e *ListNotFoundError) Error() string { return fmt.Sprintf("todo list %s not found", e.ID) }

// ForbiddenError means the user can see the todo or its list but lacks the permission.
type ForbiddenError struct{ Cause *authorization.ForbiddenError }

func (e *ForbiddenError) Error() string { return e.Cause.Error() }
func (e *ForbiddenError) Unwrap() error { return e.Cause }

// ValidationError means the input broke a field rule.
type ValidationError struct{ Errors validation.Errors }

func (e *ValidationError) Error() string { return e.Errors.Error() }
func (e *ValidationError) Unwrap() error { return e.Errors }

// IdempotencyKeyReusedError means the Idempotency-Key was used before with a different request.
type IdempotencyKeyReusedError struct{ Cause error }

func (e *IdempotencyKeyReusedError) Error() string { return e.Cause.Error() }
func (e *IdempotencyKeyReusedError) Unwrap() error { return e.Cause }

// PreconditionFailedError means the todo's version doesn't meet the request's precondition, so nothing changed.
type PreconditionFailedError struct{}

func (*PreconditionFailedError) Error() string { return domain.ErrPreconditionFailed.Error() }
func (*PreconditionFailedError) Unwrap() error { return domain.ErrPreconditionFailed }

// UnexpectedError is a failure the caller can't act on, such as the database or the authorization backend failing.
type UnexpectedError struct{ Cause error }

func (e *UnexpectedError) Error() string { return e.Cause.Error() }
func (e *UnexpectedError) Unwrap() error { return e.Cause }

func (*NotFoundError) serviceError()             {}
func (*ListNotFoundError) serviceError()         {}
func (*ForbiddenError) serviceError()            {}
func (*ValidationError) serviceError()           {}
func (*IdempotencyKeyReusedError) serviceError() {}
func (*PreconditionFailedError) serviceError()   {}
func (*UnexpectedError) serviceError()           {}

// fromCheck converts an authorization check's error: no access at all is notFound.
func fromCheck(err error, notFound Error) Error {
	var forbidden *authorization.ForbiddenError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, authorization.ErrNotFound):
		return notFound
	case errors.As(err, &forbidden):
		return &ForbiddenError{Cause: forbidden}
	default:
		return &UnexpectedError{Cause: err}
	}
}

// fromRepository converts a repository error: a missing row is notFound.
func fromRepository(err error, notFound Error) Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, repository.ErrNotFound):
		return notFound
	default:
		return &UnexpectedError{Cause: err}
	}
}

// unexpected converts a failure that has no meaning for the caller, such as a missing row where one must exist. Use
// fromRepository instead where a missing row is the caller's not found.
func unexpected(err error) Error {
	if err == nil {
		return nil
	}
	return &UnexpectedError{Cause: err}
}

// fromTx converts what a transaction returns: an Error from inside it stays as it is, and the failures the
// mechanisms used inside it report become their cases.
func fromTx(err error) Error {
	var serviceErr Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &serviceErr):
		return serviceErr
	case errors.Is(err, idempotency.ErrKeyReused):
		return &IdempotencyKeyReusedError{Cause: err}
	case errors.Is(err, domain.ErrPreconditionFailed):
		return &PreconditionFailedError{}
	default:
		return &UnexpectedError{Cause: err}
	}
}

// fromValidation converts a validator's result, which is validation.Errors or nil.
func fromValidation(err error) Error {
	var errs validation.Errors
	if errors.As(err, &errs) {
		return &ValidationError{Errors: errs}
	}
	return nil
}
