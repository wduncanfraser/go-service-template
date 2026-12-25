package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/gen/db"
)

// DefaultLockTimeout bounds how long a SELECT ... FOR NO KEY UPDATE waits for a row lock.
const DefaultLockTimeout = 5 * time.Second

// TotalPages is the number of pages needed for totalRows at pageSize (pageSize must be > 0).
func TotalPages(totalRows int64, pageSize int) int64 {
	return (totalRows + int64(pageSize) - 1) / int64(pageSize)
}

// Offset is the row offset of a 1-based page that isn't past the last, so it's at most the row count.
func Offset(page int64, pageSize int) int64 {
	return (page - 1) * int64(pageSize)
}

// PastLastPage reports whether page is beyond the last page of totalRows: a page with no rows, whose
// offset is never computed, so it can't overflow however large page is.
func PastLastPage(page, totalRows int64, pageSize int) bool {
	return page > TotalPages(totalRows, pageSize)
}

// EmptyPage is a page with no rows, for callers known in advance to have access to nothing.
func EmptyPage[T any](pageSize int, page int64) domain.Page[T] {
	return domain.Page[T]{Data: []T{}, PageNumber: page, PageSize: pageSize}
}

// NewPage assembles a page from a row count and that page's data.
func NewPage[T any](data []T, totalRows int64, pageSize int, page int64) domain.Page[T] {
	return domain.Page[T]{
		Data:       data,
		PageNumber: page,
		PageSize:   pageSize,
		TotalRows:  totalRows,
		TotalPages: TotalPages(totalRows, pageSize),
	}
}

// SetLocalLockTimeout sets lock_timeout for the rest of the current transaction only. It has no
// effect outside a transaction, so call it with a pgx.Tx.
func SetLocalLockTimeout(ctx context.Context, q db.DBTX, timeout time.Duration) error {
	// set_config(..., is_local => true) is SET LOCAL, but takes the value as a bind parameter.
	_, err := q.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)", fmt.Sprintf("%dms", timeout.Milliseconds()))
	return Wrap(err)
}
