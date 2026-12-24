package domain

import (
	"errors"
	"slices"
)

// ErrPreconditionFailed means a resource's version doesn't meet a change's VersionPrecondition, so nothing changed.
var ErrPreconditionFailed = errors.New("version precondition failed")

// VersionPrecondition is what a conditional change requires of a resource's version, checked against the version
// read under lock before anything is written. A nil *VersionPrecondition is no precondition: the change applies
// whatever the version.
type VersionPrecondition struct {
	anyVersion bool
	versions   []int64
}

// AnyVersion requires only that the resource exists.
func AnyVersion() *VersionPrecondition { return &VersionPrecondition{anyVersion: true} }

// OneOfVersions requires one of versions. With none, nothing the client sent can match, so it's never met.
func OneOfVersions(versions ...int64) *VersionPrecondition {
	return &VersionPrecondition{versions: versions}
}

// Check returns ErrPreconditionFailed if version doesn't meet p. A nil p is met by any version.
func (p *VersionPrecondition) Check(version int64) error {
	if p == nil || p.anyVersion || slices.Contains(p.versions, version) {
		return nil
	}
	return ErrPreconditionFailed
}
