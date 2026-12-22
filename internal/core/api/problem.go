// Package api holds HTTP-layer helpers shared by every feature handler: RFC 9457 Problem Details
// errors, the central error writer, shared messages and pagination parameters.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
	"github.com/wduncanfraser/go-service-template/internal/platform/httpx"
)

// Problem `type` URIs, shared by every code path that builds them so a category always reads the same.
const (
	TypeUnauthorized     = "https://example.com/errors/unauthorized"
	TypeNotFound         = "https://example.com/errors/not-found"
	TypeForbidden        = "https://example.com/errors/forbidden"
	TypeValidationFailed = "https://example.com/errors/unprocessable-entity"
	TypeBadRequest       = "https://example.com/errors/bad-request"
	TypeServerError      = "https://example.com/errors/server-error"
	TypeBadGateway       = "https://example.com/errors/bad-gateway"
)

// Fixed messages, for categories where every call site uses the same text. Categories whose detail
// varies per call site (not found embeds the id, bad request echoes the parse failure) have none.
const (
	MessageUnauthorized           = "Authentication failed, please try again"
	MessageAuthenticationRequired = "Authentication required"
	MessageValidationFailed       = "Request validation failed"
	MessageServerError            = "Unhandled error, please try again later"
	MessageProviderUnavailable    = "Sign-in provider unavailable, please try again later"
	MessageBodyTooLarge           = "Request body too large"
	MessageUnsupportedMediaType   = "Unsupported media type"
)

// ProblemContentType is the RFC 9457 media type.
const ProblemContentType = "application/problem+json"

// Error is an error that renders as a Problem Details response. Handlers return it (or wrap it) and
// the central error handler writes it; any other error renders as a 500.
type Error struct {
	Type   string
	Status int
	Detail string
	// Errors holds field-level validation messages, keyed by field path.
	Errors map[string][]string
	// Cause is the underlying error, logged but never sent to the client.
	Cause error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%d %s: %v", e.Status, e.Detail, e.Cause)
	}
	return fmt.Sprintf("%d %s", e.Status, e.Detail)
}

func (e *Error) Unwrap() error { return e.Cause }

// NotFound is a 404 problem.
func NotFound(detail string) *Error {
	return &Error{Type: TypeNotFound, Status: http.StatusNotFound, Detail: detail}
}

// Forbidden is a 403 problem.
func Forbidden(detail string) *Error {
	return &Error{Type: TypeForbidden, Status: http.StatusForbidden, Detail: detail}
}

// Unauthorized is a 401 problem.
func Unauthorized() *Error {
	return &Error{Type: TypeUnauthorized, Status: http.StatusUnauthorized, Detail: MessageUnauthorized}
}

// AuthenticationRequired is the 401 problem for a request without a valid session.
func AuthenticationRequired() *Error {
	return &Error{Type: TypeUnauthorized, Status: http.StatusUnauthorized, Detail: MessageAuthenticationRequired}
}

// MethodNotAllowed is a 405 problem. The caller sets the Allow header.
func MethodNotAllowed(detail string) *Error {
	return &Error{Type: TypeBadRequest, Status: http.StatusMethodNotAllowed, Detail: detail}
}

// BodyTooLarge is the 413 problem for a request body over the configured limit.
func BodyTooLarge(cause error) *Error {
	return &Error{
		Type: TypeBadRequest, Status: http.StatusRequestEntityTooLarge, Detail: MessageBodyTooLarge, Cause: cause,
	}
}

// UnsupportedMediaType is the 415 problem for a body that isn't application/json.
func UnsupportedMediaType(cause error) *Error {
	return &Error{
		Type: TypeBadRequest, Status: http.StatusUnsupportedMediaType, Detail: MessageUnsupportedMediaType, Cause: cause,
	}
}

// ProviderUnavailable is the 502 problem for an upstream identity provider that failed or couldn't be
// reached: not the user's fault, so not a 401.
func ProviderUnavailable(cause error) *Error {
	return &Error{Type: TypeBadGateway, Status: http.StatusBadGateway, Detail: MessageProviderUnavailable, Cause: cause}
}

// BadRequest is a 400 problem.
func BadRequest(detail string, cause error) *Error {
	return &Error{Type: TypeBadRequest, Status: http.StatusBadRequest, Detail: detail, Cause: cause}
}

// ValidationFailed is a 422 problem listing every field error.
func ValidationFailed(errs validation.Errors) *Error {
	return &Error{
		Type:   TypeValidationFailed,
		Status: http.StatusUnprocessableEntity,
		Detail: MessageValidationFailed,
		Errors: errs.ByField(),
	}
}

// ErrorWriter renders errors as Problem Details.
type ErrorWriter struct {
	Logger *slog.Logger
}

// WriteError renders err: an *Error (anywhere in the chain) as itself, anything else as a 500.
func (ew ErrorWriter) WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var problem *Error
	if !errors.As(err, &problem) {
		ew.Logger.ErrorContext(r.Context(), "unhandled error in handler", slog.Any("error", err))
		problem = &Error{Type: TypeServerError, Status: http.StatusInternalServerError, Detail: MessageServerError}
	} else if problem.Cause != nil {
		ew.Logger.DebugContext(r.Context(), "problem response", slog.Int("status", problem.Status),
			slog.Any("error", problem.Cause))
	}
	writeProblem(w, r, problem)
}

// WriteBadRequest renders a request that couldn't be parsed (bad JSON body, malformed parameter).
func (ew ErrorWriter) WriteBadRequest(w http.ResponseWriter, r *http.Request, err error) {
	ew.Logger.DebugContext(r.Context(), "bad request", slog.String("path", r.URL.Path), slog.Any("error", err))
	writeProblem(w, r, BadRequest(err.Error(), err))
}

// WriteServerError renders a generic 500, e.g. after a recovered panic.
func (ew ErrorWriter) WriteServerError(w http.ResponseWriter, r *http.Request) {
	ew.WriteError(w, r, errors.New("internal server error"))
}

func writeProblem(w http.ResponseWriter, r *http.Request, problem *Error) {
	body := genapi.ProblemDetails{
		Type:     problem.Type,
		Title:    http.StatusText(problem.Status),
		Status:   problem.Status,
		Detail:   problem.Detail,
		Instance: instance(r),
	}
	if len(problem.Errors) > 0 {
		body.Errors = &problem.Errors
	}
	w.Header().Set("Content-Type", ProblemContentType)
	w.WriteHeader(problem.Status)
	_ = json.NewEncoder(w).Encode(body) // the status is already sent; nothing useful to do on failure
}

// instance identifies this occurrence: the request id when there is one, else the request URI.
func instance(r *http.Request) string {
	if id := httpx.RequestIDFromContext(r.Context()); id != "" {
		return "urn:request:" + id
	}
	return r.URL.RequestURI()
}
