package jobstore

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/notify"
)

// TestEachStateThatAPersonActsOnHasANotice proves that a new terminal state
// cannot end a job with no notification, and that each type is in the catalog.
func TestEachStateThatAPersonActsOnHasANotice(t *testing.T) {
	t.Parallel()

	for _, s := range job.States() {
		text, ok := noticeTextOf(s)
		if want := s.Terminal() || s == job.StateRunning || s == job.StateAwaitingApproval; ok != want {
			t.Errorf("state %s has a notification = %t, want %t", s, ok, want)
		}

		if ok && !slices.Contains(notify.Types(), text.kind) {
			t.Errorf("state %s has the type %q, which is not in the catalog", s, text.kind)
		}
	}
}
