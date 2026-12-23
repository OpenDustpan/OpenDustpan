package cli

import (
	"errors"
	"testing"
)

// TestJobPlanLimitsTheSizeOfAllPages adds a page to a plan that is at the limit.
func TestJobPlanLimitsTheSizeOfAllPages(t *testing.T) {
	t.Parallel()

	for size, want := range map[int]error{jobPlanMaxTotal - 1: nil, jobPlanMaxTotal: errPlanAnswer} {
		var plan, next jobPlan

		plan.size, next.size = size, 1
		next.Changes = make([]jobPlanChange, 1)

		if err := plan.add(&next); !errors.Is(err, want) {
			t.Errorf("a page after %d bytes = %v, want %v", size, err, want)
		}
	}
}
