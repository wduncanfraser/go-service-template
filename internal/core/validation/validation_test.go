package validation_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wduncanfraser/go-service-template/internal/core/validation"
)

func TestItemName(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{"valid", "Cook dinner", ""},
		{"empty", "", "Must have at least 1 character."},
		{"at limit", strings.Repeat("x", validation.ItemNameMaxLength), ""},
		{"over limit", strings.Repeat("x", validation.ItemNameMaxLength+1), "Must have at most 255 characters."},
		{"counts runes, not bytes", strings.Repeat("é", validation.ItemNameMaxLength), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := validation.New()
			validation.Field(v, "name", tt.value, validation.ItemName()...)
			err := v.Err()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			var errs validation.Errors
			require.ErrorAs(t, err, &errs)
			want := validation.FieldError{
				Path: "name", Failure: validation.Failure{Code: validation.CodeInvalidSize, Message: tt.wantErr},
			}
			assert.Equal(t, validation.Errors{want}, errs)
		})
	}
}

func TestOptionalFieldSkipsNil(t *testing.T) {
	v := validation.New()
	validation.OptionalField(v, "description", (*string)(nil), validation.MinLength(1))
	assert.NoError(t, v.Err())

	empty := ""
	validation.OptionalField(v, "description", &empty, validation.MinLength(1))
	assert.Error(t, v.Err())
}
