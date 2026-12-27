package runnerapi

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// brokenEndedSessions fails each read of an ended session with err.
type brokenEndedSessions struct {
	runner.SessionStore

	err error
}

func (b brokenEndedSessions) EndedSession(context.Context, string) (runner.EndedSession, error) {
	var none runner.EndedSession

	return none, b.err
}

// brokenJobs fails each read of a job with err.
type brokenJobs struct{ err error }

func (b brokenJobs) Get(context.Context, job.ID) (job.Job, error) {
	var none job.Job

	return none, b.err
}

// TestLostPhaseWhileTheStoreIsLost proves that a store that does not answer gives no
// final refusal of the claim. Each other error of the two reads keeps the lost claim.
//
// Guards under test: the two checks of namespace.ErrUnavailable in lostPhase.
func TestLostPhaseWhileTheStoreIsLost(t *testing.T) {
	t.Parallel()

	other := errors.New("damaged row")

	for name, tt := range map[string]struct {
		sessions runner.SessionStore
		jobs     JobReader
		want     error
	}{
		"ended session, outage": {
			brokenEndedSessions{SessionStore: nil, err: namespace.ErrUnavailable}, restoredJobs{removed: false},
			namespace.ErrUnavailable,
		},
		"ended session, other error": {
			brokenEndedSessions{SessionStore: nil, err: other}, restoredJobs{removed: false}, runner.ErrClaimLost,
		},
		"job, outage": {
			endedSessions{SessionStore: nil}, brokenJobs{err: namespace.ErrUnavailable}, namespace.ErrUnavailable,
		},
		"job, other error": {endedSessions{SessionStore: nil}, brokenJobs{err: other}, runner.ErrClaimLost},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := new(Handler)
			h.handoffs, h.jobs = tt.sessions, tt.jobs

			err := h.lostPhase(t.Context(), "rps-1")
			if !errors.Is(err, tt.want) {
				t.Fatalf("lostPhase = %v, want %v", err, tt.want)
			}

			if errors.Is(tt.want, namespace.ErrUnavailable) && errors.Is(err, runner.ErrClaimLost) {
				t.Fatalf("lostPhase = %v, want no lost claim during an outage", err)
			}
		})
	}
}
