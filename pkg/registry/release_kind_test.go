package registry_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/registry"
)

// TestRelease_UnknownKindRefused sends a kind with no release rules straight to
// the kind dispatch of Release.Validate, as if Address.Validate did not exist.
// It fails when the default branch is removed.
func TestRelease_UnknownKindRefused(t *testing.T) {
	t.Parallel()

	for _, kind := range []registry.Kind{"pulumi", "", "Provider"} {
		if err := registry.ValidateKindForTest(kind); !errors.Is(err, registry.ErrInvalid) {
			t.Errorf("kind %q: dispatch = %v, want ErrInvalid", kind, err)
		}
	}
}
