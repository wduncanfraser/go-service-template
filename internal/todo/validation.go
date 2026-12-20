package todo

import (
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
)

// Validate checks a create request. It returns validation.Errors on failure.
func (c ForCreate) Validate() error {
	v := validation.New()
	validation.Field(v, "name", c.Name, validation.ItemName()...)
	return v.Err()
}

// Validate checks an update request. It returns validation.Errors on failure.
func (u ForUpdate) Validate() error {
	v := validation.New()
	validation.Field(v, "name", u.Name, validation.ItemName()...)
	return v.Err()
}
