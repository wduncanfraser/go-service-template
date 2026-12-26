// Package idempotency makes creates safe to retry. A request that sends an Idempotency-Key creates once; a retry
// with the same key and the same request gets the first response again. The key is stored in the create's own
// transaction, so it commits or rolls back with what was created.
package idempotency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/wduncanfraser/go-service-template/internal/core/repository"
)

// Header is the header a client sends to make a create idempotent.
const Header = "Idempotency-Key"

// Error is every way Run itself fails. The set is closed (sealed) by the unexported method, and gochecksumtype
// checks that a type switch over it covers every case.
//
//sumtype:decl
type Error interface {
	error
	idempotencyError()
}

// KeyReusedError means the key was used before with a different request (another body, or another endpoint).
type KeyReusedError struct{}

func (*KeyReusedError) Error() string { return "idempotency key already used for a different request" }

// UnexpectedError means storing or reading the key failed. Its cause is opaque (repository.Opaque).
type UnexpectedError struct{ Cause error }

func (e *UnexpectedError) Error() string { return e.Cause.Error() }
func (e *UnexpectedError) Unwrap() error { return e.Cause }

func (*KeyReusedError) idempotencyError()  {}
func (*UnexpectedError) idempotencyError() {}

// Key is an Idempotency-Key a user sent, with the fingerprint of the request that carried it. Keys are scoped to
// their user, so two users' identical keys are different keys.
type Key struct {
	UserID      string
	Key         string
	Fingerprint string
}

// Fingerprint is the hex SHA-256 of "METHOD path\nbody": the request path without its query string, in lower case (an
// id may be spelled in either), and the body's bytes as sent. A retry must match it byte for byte, so the same body
// re-encoded (other whitespace, other member order) is a different request.
func Fingerprint(method, path string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method + " " + strings.ToLower(path) + "\n"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// Response is what a retry replays: the first request's status and body, byte for byte.
type Response struct {
	Status int
	Body   []byte
}

// storedKey is a key as a retry finds it: the first request's fingerprint, and the response to replay (nil
// for a row no create finished).
type storedKey struct {
	Fingerprint string
	Response    *Response
}

// Request is what makes a create idempotent: the key, and the response to store for it. Render maps the created
// value to the response body, which is stored as its JSON; it comes from the handler, so services never see API
// types.
type Request[T any] struct {
	Key    Key
	Status int
	Render func(T) any
}

// Outcome is the result of an idempotent create. Value and Response together: created, with the response stored for
// the key. Value alone: created, by a request without a key. Response alone: replayed, because the key was used
// before with the same request, and nothing was created.
type Outcome[T any] struct {
	// Value is what was created; the zero value when replayed.
	Value T
	// Response is what was stored for the key: the first response, or this one. Nil for a request without a key.
	Response *Response
}

// Keys runs creates idempotently, with their keys in the idempotency_key table.
type Keys struct {
	repo idempotencyRepository
	ttl  time.Duration
}

// NewKeys returns Keys remembered for ttl.
func NewKeys(ttl time.Duration) *Keys { return &Keys{ttl: ttl} }

// Run runs create in tx, the caller's transaction, unless req's key was used before. With a nil req it just runs
// create.
//
// A concurrent request with the same key waits for this transaction, then replays its response. A failed create
// stores nothing (the caller rolls tx back), so its key can be retried.
//
// Returns an Outcome, create's own error unchanged, or Run's own failure (an Error) converted by fromErr, so the
// caller maps every case into its own error type. E should be an interface type: a nil pointer of a concrete type
// isn't a nil error.
func Run[T any, E error](
	ctx context.Context, k *Keys, tx pgx.Tx, req *Request[T], create func() (T, E), fromErr func(Error) E,
) (Outcome[T], E) {
	var noErr E
	if req == nil {
		v, err := create()
		return Outcome[T]{Value: v}, err
	}
	replay, claimErr := k.claim(ctx, tx, req.Key)
	if claimErr != nil {
		return Outcome[T]{}, fromErr(claimErr)
	}
	if replay != nil {
		return Outcome[T]{Response: replay}, noErr
	}
	v, err := create()
	if error(err) != nil {
		return Outcome[T]{}, err
	}
	body, encodeErr := json.Marshal(req.Render(v))
	if encodeErr != nil {
		return Outcome[T]{}, fromErr(&UnexpectedError{Cause: repository.Opaque("encode response", encodeErr)})
	}
	response := Response{Status: req.Status, Body: body}
	if err := k.repo.complete(ctx, tx, req.Key, response); err != nil {
		return Outcome[T]{}, fromErr(&UnexpectedError{Cause: repository.Opaque("store idempotency key response", err)})
	}
	return Outcome[T]{Value: v, Response: &response}, noErr
}

// claim claims key, returning nil if this request owns it now, or the response to replay if it was used before.
func (k *Keys) claim(ctx context.Context, tx pgx.Tx, key Key) (*Response, Error) {
	owned, err := k.repo.claim(ctx, tx, key, k.ttl)
	if err != nil {
		return nil, &UnexpectedError{Cause: repository.Opaque("claim idempotency key", err)}
	}
	if owned {
		return nil, nil
	}
	stored, err := k.repo.get(ctx, tx, key)
	if err != nil {
		return nil, &UnexpectedError{Cause: repository.Opaque("read idempotency key", err)}
	}
	if stored.Fingerprint != key.Fingerprint {
		return nil, &KeyReusedError{}
	}
	// A committed row always has its response; one without is a row no create finished.
	if stored.Response == nil {
		return nil, &UnexpectedError{Cause: errors.New("idempotency key has no response")}
	}
	return stored.Response, nil
}

type fingerprintKey struct{}

// WithFingerprint returns ctx carrying the fingerprint of the request it belongs to.
func WithFingerprint(ctx context.Context, fingerprint string) context.Context {
	return context.WithValue(ctx, fingerprintKey{}, fingerprint)
}

// NewRequest returns the Request for a create whose user sent key (nil when they sent none, which gives a nil
// Request), with the fingerprint FingerprintRequests put in ctx, and the status and body (render) to store.
func NewRequest[T any](
	ctx context.Context, userID string, key *string, status int, render func(T) any,
) (*Request[T], error) {
	if key == nil {
		return nil, nil
	}
	fingerprint, ok := ctx.Value(fingerprintKey{}).(string)
	if !ok {
		return nil, errors.New("idempotency: no request fingerprint; is FingerprintRequests installed?")
	}
	return &Request[T]{Key: Key{UserID: userID, Key: *key, Fingerprint: fingerprint}, Status: status, Render: render}, nil
}
