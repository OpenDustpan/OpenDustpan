package job

import (
	"fmt"
	"strings"
	"testing"
)

// TestUndecidedPlanReason proves that the audit reason names a known cause with
// a fixed text, and never the text of another error.
func TestUndecidedPlanReason(t *testing.T) {
	t.Parallel()

	const hostile = "text of a store"

	for _, cause := range []error{ErrPlanStarter, ErrPlanCredential} {
		got := undecidedPlanReason(fmt.Errorf("%w: %s", cause, hostile))
		if !strings.Contains(got, cause.Error()) || strings.Contains(got, hostile) {
			t.Errorf("reason of %v = %q", cause, got)
		}
	}

	held := fmt.Errorf("%w: warn, decision record gdr-1", ErrPlanHeld)
	if got := undecidedPlanReason(held); !strings.Contains(got, "gdr-1") {
		t.Errorf("reason of a held plan = %q, want the record", got)
	}

	if got := undecidedPlanReason(fmt.Errorf("%w: %s", ErrConflict, hostile)); strings.Contains(got, hostile) {
		t.Errorf("reason of another error = %q", got)
	}
}
