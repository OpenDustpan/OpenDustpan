package job

import (
	"fmt"
	"strings"
	"testing"
)

// TestUndecidedPlan proves that the audit reason names a known cause with
// a fixed text, and never the text of another error.
func TestUndecidedPlan(t *testing.T) {
	t.Parallel()

	const hostile = "text of a store"

	for cause, want := range map[error]PlanHolder{
		ErrPlanStarter: PlanHolderStarter, ErrPlanCredential: PlanHolderCredential,
	} {
		holder, got := undecidedPlan(fmt.Errorf("%w: %s", cause, hostile))
		if holder != want || !strings.Contains(got, cause.Error()) || strings.Contains(got, hostile) {
			t.Errorf("reason of %v = %q", cause, got)
		}
	}

	held := fmt.Errorf("%w: warn, decision record gdr-1", ErrPlanHeld)
	if holder, got := undecidedPlan(held); holder != "" || !strings.Contains(got, "gdr-1") {
		t.Errorf("reason of a held plan = %q, want the record", got)
	}

	if holder, got := undecidedPlan(
		fmt.Errorf("%w: %s", ErrConflict, hostile),
	); holder != "" ||
		strings.Contains(got, hostile) {
		t.Errorf("reason of another error = %q", got)
	}
}
