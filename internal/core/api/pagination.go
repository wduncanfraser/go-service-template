package api

import (
	"fmt"

	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

// Pagination defaults and bounds, matching the PageSize and PageNumber parameters in the spec.
const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// PageParams resolves optional pageSize/page query parameters, applying defaults and rejecting
// values outside the spec's bounds with a 400.
func PageParams(pageSize, page *int) (size, number int, err error) {
	size, number = DefaultPageSize, 1
	if pageSize != nil {
		size = *pageSize
	}
	if page != nil {
		number = *page
	}
	if size < 1 || size > MaxPageSize {
		return 0, 0, BadRequest(fmt.Sprintf("pageSize must be between 1 and %d", MaxPageSize), nil)
	}
	if number < 1 {
		return 0, 0, BadRequest("page must be at least 1", nil)
	}
	return size, number, nil
}

// PaginationToContract maps a page's metadata to the API contract.
func PaginationToContract[T any](p domain.Page[T]) genapi.PaginationMetadata {
	return genapi.PaginationMetadata{
		Page:       p.PageNumber,
		PageSize:   p.PageSize,
		TotalPages: p.TotalPages,
		TotalRows:  p.TotalRows,
	}
}
