package repository_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"

	"github.com/wduncanfraser/go-service-template/internal/core/repository"
)

func TestPagination(t *testing.T) {
	assert.Equal(t, int64(0), repository.TotalPages(0, 20))
	assert.Equal(t, int64(1), repository.TotalPages(20, 20))
	assert.Equal(t, int64(2), repository.TotalPages(21, 20))
	assert.Equal(t, int64(0), repository.Offset(1, 20))
	assert.Equal(t, int64(40), repository.Offset(3, 20))

	page := repository.NewPage([]int{1, 2}, 5, 2, 1)
	assert.Equal(t, int64(3), page.TotalPages)
	assert.Empty(t, repository.EmptyPage[int](20, 1).Data)
}

func TestWrap(t *testing.T) {
	assert.NoError(t, repository.Wrap(nil))
	assert.ErrorIs(t, repository.Wrap(pgx.ErrNoRows), repository.ErrNotFound)
	assert.ErrorIs(t, repository.Wrap(&pgconn.PgError{Code: "23505"}), repository.ErrConstraintViolation)
	assert.ErrorIs(t, repository.Wrap(&pgconn.PgError{Code: "55P03"}), repository.ErrLockTimeout)

	other := errors.New("boom")
	wrapped := repository.Wrap(other)
	assert.ErrorIs(t, wrapped, other)
	assert.NotErrorIs(t, wrapped, repository.ErrNotFound)
}

func TestExpectOne(t *testing.T) {
	assert.NoError(t, repository.ExpectOne(1, nil))
	assert.ErrorIs(t, repository.ExpectOne(0, nil), repository.ErrNotFound)
	assert.Error(t, repository.ExpectOne(2, nil))
	assert.NoError(t, repository.IgnoreNotFound(repository.ErrNotFound))

	replacement := errors.New("list not found")
	assert.Equal(t, replacement, repository.ReplaceNotFound(repository.ErrNotFound, replacement))
	assert.NoError(t, repository.ReplaceNotFound(nil, replacement))
}
