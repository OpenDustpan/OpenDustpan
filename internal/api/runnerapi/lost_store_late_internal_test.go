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

// errDamagedRow is an error of the store that is no outage.
var errDamagedRow = errors.New("damaged row")

// TestLostPhaseWhileTheStoreIsLost proves that a store that does not answer gives no
// final refusal of the claim. Each other error of the two reads keeps the lost claim.
//
// Guards under test: the two checks of namespace.ErrUnavailable in lostPhase.
func TestLostPhaseWhileTheStoreIsLost(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		sessions runner.SessionStore
		jobs     JobReader
		want     error
	}{
		"ended session, outage": {
			sessions: brokenEndedSessions{SessionStore: nil, err: namespace.ErrUnavailable},
			jobs:     restoredJobs{removed: false}, want: namespace.ErrUnavailable,
		},
		"ended session, other error": {
			sessions: brokenEndedSessions{SessionStore: nil, err: errDamagedRow},
			jobs:     restoredJobs{removed: false}, want: runner.ErrClaimLost,
		},
		"job, outage": {
			sessions: endedSessions{SessionStore: nil},
			jobs:     brokenJobs{err: namespace.ErrUnavailable}, want: namespace.ErrUnavailable,
		},
		"job, other error": {
			sessions: endedSessions{SessionStore: nil},
			jobs:     brokenJobs{err: errDamagedRow}, want: runner.ErrClaimLost,
		},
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
