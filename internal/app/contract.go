package app

import (
	"errors"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/wduncanfraser/go-service-template/internal/core/api"
	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

// contractViolation turns a request validation error into a 400 whose item says what's wrong and where, in
// the service's own words: a parameter or header by its name, a body member by its JSON Pointer, and a body that can't
// be parsed by the empty pointer. kin-openapi's messages, which quote the schema, are only logged.
func contractViolation(err error) *api.Error {
	var reqErr *openapi3filter.RequestError
	if !errors.As(err, &reqErr) {
		return api.ContractViolation(nil, err)
	}
	var (
		schemaErr *openapi3.SchemaError
		code      validation.Code
		pointer   []string
	)
	switch {
	case errors.As(reqErr.Err, &schemaErr):
		code, pointer = api.KeywordCode(schemaErr.SchemaField), schemaErr.JSONPointer()
	case errors.Is(reqErr.Err, openapi3filter.ErrInvalidRequired):
		code = validation.CodeFieldRequired
	case reqErr.Parameter != nil:
		code = validation.CodeInvalidFormat
	default:
		code = validation.CodeRequestDeserializationError
	}
	var item genapi.ErrorItem
	switch {
	case reqErr.Parameter != nil && reqErr.Parameter.In == openapi3.ParameterInHeader:
		item = api.HeaderError(reqErr.Parameter.Name, code)
	case reqErr.Parameter != nil:
		item = api.ParameterError(reqErr.Parameter.Name, code)
	default:
		item = api.BodyError(api.JSONPointer(pointer...), code)
	}
	return api.ContractViolation([]genapi.ErrorItem{item}, err)
}
