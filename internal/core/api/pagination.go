package api

import (
	"github.com/wduncanfraser/go-service-template/internal/core/domain"
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

// Pagination defaults and bounds, matching the PageSize and PageNumber parameters in the spec.
const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// PageParams resolves optional pageSize/page query parameters, applying defaults and rejecting
// values outside the spec's bounds with a contract-violation 400. The request validator rejects them
// first; this keeps a handler safe without it.
func PageParams(pageSize *int, page *int64) (size int, number int64, err error) {
	size, number = DefaultPageSize, 1
	if pageSize != nil {
		size = *pageSize
	}
	if page != nil {
		number = *page
	}
	var items []genapi.ErrorItem
	switch {
	case size < 1:
		items = append(items, ParameterError("pageSize", validation.CodeValueTooSmall))
	case size > MaxPageSize:
		items = append(items, ParameterError("pageSize", validation.CodeValueTooLarge))
	}
	if number < 1 {
		items = append(items, ParameterError("page", validation.CodeValueTooSmall))
	}
	if len(items) > 0 {
		return 0, 0, ContractViolation(items, nil)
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
