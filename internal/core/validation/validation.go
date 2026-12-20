// Package validation is a small, dependency-free field validator for domain input models.
//
// Rules are plain functions, so shared rules (ItemName) and module-specific ones compose the same
// way konform rules do in the Kotlin template. Usage:
//
//	v := validation.New()
//	validation.Field(v, "name", in.Name, validation.ItemName()...)
//	validation.OptionalField(v, "description", in.Description, validation.MinLength(1))
//	return v.Err()
package validation

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// ItemNameMaxLength is the maximum length of a list or todo name.
const ItemNameMaxLength = 255

// FieldError is one failed rule on one field.
type FieldError struct {
	Path    string
	Message string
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

// ByField groups messages by field path, the shape of Problem Details `errors`.
func (e Errors) ByField() map[string][]string {
	out := make(map[string][]string, len(e))
	for _, fe := range e {
		out[fe.Path] = append(out[fe.Path], fe.Message)
	}
	return out
}

// Rule checks a value and returns a message if it fails, or "" if it passes.
type Rule[T any] func(value T) string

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
		if msg := rule(value); msg != "" {
			v.errs = append(v.errs, FieldError{Path: path, Message: msg})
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
	return func(s string) string {
		if utf8.RuneCountInString(s) < n {
			return fmt.Sprintf("must have at least %d characters", n)
		}
		return ""
	}
}

// MaxLength allows at most n characters (runes, not bytes).
func MaxLength(n int) Rule[string] {
	return func(s string) string {
		if utf8.RuneCountInString(s) > n {
			return fmt.Sprintf("must have at most %d characters", n)
		}
		return ""
	}
}

// ItemName is the shared rule set for list and todo names: 1 to ItemNameMaxLength characters.
func ItemName() []Rule[string] {
	return []Rule[string]{MinLength(1), MaxLength(ItemNameMaxLength)}
}
