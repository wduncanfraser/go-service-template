package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/wduncanfraser/go-service-template/internal/core/domain"
)

const (
	// TypePreconditionFailed is a conditional change whose If-Match no longer matches the resource's version.
	TypePreconditionFailed = "https://example.com/errors/precondition-failed"
	// MessagePreconditionFailed is the detail of every 412.
	MessagePreconditionFailed = "Resource has changed since it was read; fetch it again and retry"
)

// ETag is the entity tag (RFC 9110) of a resource at version: the version in double quotes, always strong.
func ETag(version int64) string {
	return `"` + strconv.FormatInt(version, 10) + `"`
}

// ParseIfMatch is the precondition an If-Match header states, or nil without one. "*" is domain.AnyVersion.
// Otherwise it's the versions of the listed tags; comparison is strong, so a weak tag never matches, nor does one
// that isn't a version this service issued. The header's syntax was already checked against the contract.
func ParseIfMatch(header *string) *domain.VersionPrecondition {
	if header == nil {
		return nil
	}
	if strings.TrimSpace(*header) == "*" {
		return domain.AnyVersion()
	}
	var versions []int64
	for tag := range strings.SplitSeq(*header, ",") {
		tag = strings.TrimSpace(tag)
		if strings.HasPrefix(tag, "W/") {
			continue
		}
		// Strong comparison is of the whole tag, so "01" isn't version 1's "1".
		if version, err := strconv.ParseInt(strings.Trim(tag, `"`), 10, 64); err == nil && ETag(version) == tag {
			versions = append(versions, version)
		}
	}
	return domain.OneOfVersions(versions...)
}

// PreconditionFailed is the 412 for a change whose If-Match no longer matches the resource's version.
func PreconditionFailed(cause error) *Error {
	return &Error{
		Type: TypePreconditionFailed, Status: http.StatusPreconditionFailed, Detail: MessagePreconditionFailed,
		Cause: cause,
	}
}

// storedETag is the ETag of a stored create body's version, or "" for a body without one (stored before resources
// had a version).
func storedETag(body []byte) string {
	var versioned struct {
		Version *int64 `json:"version"`
	}
	if json.Unmarshal(body, &versioned) != nil || versioned.Version == nil {
		return ""
	}
	return ETag(*versioned.Version)
}
