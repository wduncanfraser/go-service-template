package todolist

import (
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
)

// Validate checks a create request. It returns a *ValidationError on failure.
func (c ForCreate) Validate() Error {
	v := validation.New()
	validation.Field(v, "name", c.Name, validation.ItemName()...)
	validation.OptionalField(v, "description", c.Description, validation.MinLength(1))
	return fromValidation(v.Err())
}

// Validate checks an update request. It returns a *ValidationError on failure.
func (u ForUpdate) Validate() Error {
	v := validation.New()
	validation.Field(v, "name", u.Name, validation.ItemName()...)
	validation.OptionalField(v, "description", u.Description, validation.MinLength(1))
	return fromValidation(v.Err())
}
