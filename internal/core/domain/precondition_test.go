package domain_test

import (
	"errors"
	"testing"

	"github.com/wduncanfraser/go-service-template/internal/core/domain"
)

func TestVersionPrecondition(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		precondition *domain.VersionPrecondition
		version      int64
		met          bool
	}{
		{"no precondition", nil, 3, true},
		{"any version", domain.AnyVersion(), 3, true},
		{"one of, matching", domain.OneOfVersions(1, 3), 3, true},
		{"one of, not matching", domain.OneOfVersions(1, 3), 2, false},
		{"none can match", domain.OneOfVersions(), 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := c.precondition.Check(c.version)
			if c.met && err != nil {
				t.Errorf("Check(%d) = %v, want nil", c.version, err)
			}
			if !c.met && !errors.Is(err, domain.ErrPreconditionFailed) {
				t.Errorf("Check(%d) = %v, want ErrPreconditionFailed", c.version, err)
			}
		})
	}
}
