// Package domain holds domain types shared across feature modules.
package domain

// Page is one page of results plus the metadata describing it.
type Page[T any] struct {
	Data       []T
	PageNumber int64
	PageSize   int
	TotalRows  int64
	TotalPages int64
}

// MapPage converts a page's items, keeping its metadata.
func MapPage[T, U any](p Page[T], f func(T) U) Page[U] {
	data := make([]U, len(p.Data))
	for i, item := range p.Data {
		data[i] = f(item)
	}
	return Page[U]{
		Data:       data,
		PageNumber: p.PageNumber,
		PageSize:   p.PageSize,
		TotalRows:  p.TotalRows,
		TotalPages: p.TotalPages,
	}
}
