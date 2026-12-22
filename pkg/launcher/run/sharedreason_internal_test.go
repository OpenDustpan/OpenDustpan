package run

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestSharedDeniedReasons proves that each check of a shared-volume read has a
// reason that the server accepts in a step end.
func TestSharedDeniedReasons(t *testing.T) {
	t.Parallel()

	for _, c := range launcher.SharedChecks() {
		if r := sharedDeniedReason(c); !slices.Contains(protocol.HelperDeniedReasons(), r) {
			t.Errorf("the check %q has no reason %q in the step end", c, r)
		}
	}
}
