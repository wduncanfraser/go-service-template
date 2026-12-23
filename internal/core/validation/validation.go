// Package validation is a small, dependency-free field validator for domain input models.
//
// Rules are plain functions, so shared rules (ItemName) and module-specific ones compose. Usage:
//
//	v := validation.New()
//	validation.Field(v, "name", in.Name, validation.ItemName()...)
//	validation.OptionalField(v, "description", in.Description, validation.MinLength(1))
//
// Each rule's Failure carries a Code, so the API can report it.
//
//	return v.Err()
package validation

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// ItemNameMaxLength is the maximum length of a list or todo name.
const ItemNameMaxLength = 255

// Code is a machine-readable error code: the `code` of an error item, as the API contract lists them.
type Code string

// The error codes. Rules use the ones that describe them; the HTTP layer uses all of them for requests that
// don't match the API contract.
const (
	CodeFieldRequired               Code = "FIELD_REQUIRED"
	CodeGenericValidationError      Code = "GENERIC_VALIDATION_ERROR"
	CodeIdempotencyKeyReused        Code = "IDEMPOTENCY_KEY_REUSED"
	CodeInvalidFormat               Code = "INVALID_FORMAT"
	CodeInvalidSize                 Code = "INVALID_SIZE"
	CodeRequestDeserializationError Code = "REQUEST_DESERIALIZATION_ERROR"
	CodeValueTooLarge               Code = "VALUE_TOO_LARGE"
	CodeValueTooSmall               Code = "VALUE_TOO_SMALL"
)

// Failure is a failed rule: its code and a human-readable message.
type Failure struct {
	Code    Code
	Message string
}

// FieldError is one failed rule on one field. Path names the field with dots for nesting ("name", "a.b").
type FieldError struct {
	Path string
	Failure
}

// Errors is a non-empty set of field errors. It implements error.
type Errors []FieldError

func (e Errors) Error() string {
	parts := make([]string, len(e))
	for i, fe := range e {
		parts[i] = fe.Path + ": " + fe.Message
	}
	return "validation failed: " + strings.Join(parts, "; ")
}

// Rule checks a value and returns its failure, or nil if it passes.
type Rule[T any] func(value T) *Failure

// Validator accumulates field errors.
type Validator struct{ errs Errors }

// New returns an empty Validator.
func New() *Validator { return &Validator{} }

// Err returns the accumulated Errors, or nil if every rule passed.
func (v *Validator) Err() error {
	if len(v.errs) == 0 {
		return nil
	}
	return v.errs
}

// Field applies rules to a required value.
func Field[T any](v *Validator, path string, value T, rules ...Rule[T]) {
	for _, rule := range rules {
		if failure := rule(value); failure != nil {
			v.errs = append(v.errs, FieldError{Path: path, Failure: *failure})
		}
	}
}

// OptionalField applies rules only when value is present (non-nil).
func OptionalField[T any](v *Validator, path string, value *T, rules ...Rule[T]) {
	if value != nil {
		Field(v, path, *value, rules...)
	}
}

// MinLength requires at least n characters (runes, not bytes).
func MinLength(n int) Rule[string] {
	return func(s string) *Failure {
		if utf8.RuneCountInString(s) < n {
			return &Failure{Code: CodeInvalidSize, Message: fmt.Sprintf("Must have at least %s.", characters(n))}
		}
		return nil
	}
}

// MaxLength allows at most n characters (runes, not bytes).
func MaxLength(n int) Rule[string] {
	return func(s string) *Failure {
		if utf8.RuneCountInString(s) > n {
			return &Failure{Code: CodeInvalidSize, Message: fmt.Sprintf("Must have at most %s.", characters(n))}
		}
		return nil
	}
}

func characters(n int) string {
	if n == 1 {
		return "1 character"
	}
	return fmt.Sprintf("%d characters", n)
}

// ItemName is the shared rule set for list and todo names: 1 to ItemNameMaxLength characters.
func ItemName() []Rule[string] {
	return []Rule[string]{MinLength(1), MaxLength(ItemNameMaxLength)}
}
