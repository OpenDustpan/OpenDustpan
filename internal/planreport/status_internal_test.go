package planreport

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
)

// TestUnknownStateFails sends an unknown state directly to status. New refuses it
// first, and this layer does not rely on New.
func TestUnknownStateFails(t *testing.T) {
	t.Parallel()

	for _, state := range []State{"", "good"} {
		var u Unit

		u.State = state

		if got := u.status(); got != forge.StatusFailure {
			t.Errorf("status of %q = %s, want a failure", state, got)
		}
	}
}
