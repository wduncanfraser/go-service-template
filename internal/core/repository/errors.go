// Package repository holds helpers shared by every feature repository: error classification,
// row-count checks, pagination math and lock timeouts.
package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Sentinel errors returned (wrapped) by repositories. Match them with errors.Is.
var (
	// ErrNotFound means the targeted record does not exist.
	ErrNotFound = errors.New("record not found")
	// ErrConstraintViolation means the write violated a database constraint (SQLSTATE class 23).
	ErrConstraintViolation = errors.New("constraint violation")
	// ErrLockTimeout means lock_timeout elapsed waiting for a row lock (SQLSTATE 55P03).
	ErrLockTimeout = errors.New("lock timeout")
)

const (
	sqlStateLockNotAvailable    = "55P03"
	sqlStateIntegrityClassStart = "23"
)

// Wrap classifies a pgx error into the sentinels above, keeping the original error in the chain.
// nil stays nil; unclassified errors are wrapped as-is.
func Wrap(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == sqlStateLockNotAvailable:
			return fmt.Errorf("%w: %w", ErrLockTimeout, err)
		case len(pgErr.Code) >= 2 && pgErr.Code[:2] == sqlStateIntegrityClassStart:
			return fmt.Errorf("%w: %w", ErrConstraintViolation, err)
		}
	}
	return fmt.Errorf("query failed: %w", err)
}

// ExpectOne checks the affected-row count of an update or delete: nil for 1, ErrNotFound for 0,
// and an error for more than 1 (a query that should target one row matched several).
func ExpectOne(rows int64, err error) error {
	if err != nil {
		return Wrap(err)
	}
	switch {
	case rows == 0:
		return ErrNotFound
	case rows > 1:
		return fmt.Errorf("expected 0 or 1 affected rows, got %d", rows)
	default:
		return nil
	}
}

// IgnoreNotFound returns nil for ErrNotFound and err otherwise.
func IgnoreNotFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Opaque wraps err for the callers of a mechanism built on a repository, such as the job queue. Its message keeps
// err's, for the logs, but the repository's sentinels and pgx's types can't be matched through it, so callers can't
// come to depend on how the mechanism stores things. Context cancellation and deadlines still match, so a request
// whose client went away is still recognized.
func Opaque(msg string, err error) error {
	return &opaqueError{msg: msg, err: err}
}

type opaqueError struct {
	msg string
	err error
}

func (e *opaqueError) Error() string { return e.msg + ": " + e.err.Error() }

// Is matches only context cancellation and deadlines; there's no Unwrap, so nothing else in the chain matches.
func (e *opaqueError) Is(target error) bool {
	return (target == context.Canceled || target == context.DeadlineExceeded) && errors.Is(e.err, target)
}
