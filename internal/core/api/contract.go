package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/wduncanfraser/go-service-template/internal/core/validation"
	genapi "github.com/wduncanfraser/go-service-template/internal/gen/api"
)

// MessageContractViolation is the detail of a 400 for a request that doesn't match the API specification. The
// Problem's errors say what's wrong and where.
const MessageContractViolation = "The request doesn't match the API specification"

// ContractViolation is the 400 for a request that doesn't match the API specification, with an item for each error.
func ContractViolation(items []genapi.ErrorItem, cause error) *Error {
	return &Error{
		Type: TypeBadRequest, Status: http.StatusBadRequest, Detail: MessageContractViolation, Errors: items, Cause: cause,
	}
}

// contractDetail is the detail of an error item in a contract-violation 400: fixed per code, whichever library
// caught the violation, so a library upgrade can't change the API's error output.
func contractDetail(code validation.Code) string {
	switch code {
	case validation.CodeFieldRequired:
		return "Is required."
	case validation.CodeInvalidFormat:
		return "Has an invalid type or format."
	case validation.CodeInvalidSize:
		return "Does not meet the length constraint."
	case validation.CodeValueTooSmall:
		return "Is below the minimum."
	case validation.CodeValueTooLarge:
		return "Is above the maximum."
	case validation.CodeRequestDeserializationError:
		return "Could not be parsed as JSON."
	case validation.CodeIdempotencyKeyReused:
		return "Was already used for a different request."
	case validation.CodeGenericValidationError:
		return "Is invalid."
	default:
		return "Is invalid."
	}
}

// BodyError is a contract violation in a member of the request body, located by its JSON Pointer ("" is the
// whole body).
func BodyError(pointer string, code validation.Code) genapi.ErrorItem {
	return genapi.ErrorItem{Pointer: &pointer, Code: string(code), Detail: contractDetail(code)}
}

// ParameterError is a contract violation in a query or path parameter.
func ParameterError(name string, code validation.Code) genapi.ErrorItem {
	return genapi.ErrorItem{Parameter: &name, Code: string(code), Detail: contractDetail(code)}
}

// HeaderError is a contract violation in a request header, or a header the request can't use (such as a reused
// idempotency key).
func HeaderError(name string, code validation.Code) genapi.ErrorItem {
	return genapi.ErrorItem{Header: &name, Code: string(code), Detail: contractDetail(code)}
}

// KeywordCode is the error code for a failed JSON Schema keyword, such as "maxLength".
func KeywordCode(keyword string) validation.Code {
	switch keyword {
	case "required":
		return validation.CodeFieldRequired
	case "type", "nullable", "format", "pattern":
		return validation.CodeInvalidFormat
	case "minLength", "maxLength", "minItems", "maxItems":
		return validation.CodeInvalidSize
	case "minimum", "exclusiveMinimum":
		return validation.CodeValueTooSmall
	case "maximum", "exclusiveMaximum":
		return validation.CodeValueTooLarge
	default:
		return validation.CodeGenericValidationError
	}
}

// JSONPointer is the RFC 6901 pointer for a path's segments; no segments is the whole document, "".
func JSONPointer(segments ...string) string {
	var b strings.Builder
	escape := strings.NewReplacer("~", "~0", "/", "~1")
	for _, segment := range segments {
		b.WriteString("/")
		b.WriteString(escape.Replace(segment))
	}
	return b.String()
}

// validationItems are the error items for failed business rules, with each rule's own message.
func validationItems(errs validation.Errors) []genapi.ErrorItem {
	items := make([]genapi.ErrorItem, len(errs))
	for i, fe := range errs {
		pointer := JSONPointer(strings.Split(fe.Path, ".")...)
		items[i] = genapi.ErrorItem{Pointer: &pointer, Code: string(fe.Code), Detail: fe.Message}
	}
	return items
}

// bindingViolation names the source of an error from the generated parameter binding or body decoding.
func bindingViolation(err error) *Error {
	var (
		required     *genapi.RequiredParamError
		invalid      *genapi.InvalidParamFormatError
		unmarshaling *genapi.UnmarshalingParamError
		tooMany      *genapi.TooManyValuesForParamError
	)
	var item genapi.ErrorItem
	switch {
	case errors.As(err, &required):
		item = ParameterError(required.ParamName, validation.CodeFieldRequired)
	case errors.As(err, &invalid):
		item = ParameterError(invalid.ParamName, validation.CodeInvalidFormat)
	case errors.As(err, &unmarshaling):
		item = ParameterError(unmarshaling.ParamName, validation.CodeInvalidFormat)
	case errors.As(err, &tooMany):
		item = ParameterError(tooMany.ParamName, validation.CodeInvalidFormat)
	default:
		item = BodyError("", validation.CodeRequestDeserializationError)
	}
	return ContractViolation([]genapi.ErrorItem{item}, err)
}
