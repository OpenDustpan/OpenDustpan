package jobstore_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestDispatchRestartsOnlyAPlanOrHeldPhase proves that the store itself starts the
// ended operation of a plan phase or of a held phase again, and never one of a
// phase that ran or that began a change. No event gives the refused rows. For a
// phase that changes, it names the last claim that the row knows, so that a row
// that is older than its operation gets a refusal.
func TestDispatchRestartsOnlyAPlanOrHeldPhase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		kind     job.PhaseKind
		claims   int
		held     int64
		begun    bool
		finished bool
		restarts int
		// last is the last claim that the store must ask for.
		last int64
		want error
	}{
		{"a plan phase with no claim", job.PhasePlan, 0, 0, false, false, 0, 0, nil},
		{"a plan phase after a replan", job.PhasePlan, 1, 0, false, false, 1, jobstore.AnyClaim, nil},
		{"an apply phase with no claim", job.PhaseApply, 0, 0, false, false, 1, 0, nil},
		{"an apply phase that had a claim", job.PhaseApply, 1, 0, false, false, 0, 0, job.ErrInvalid},
		{"a held apply phase", job.PhaseApply, 1, 7, false, false, 1, 7, nil},
		{"a held apply phase that began a change", job.PhaseApply, 1, 7, true, false, 0, 0, job.ErrInvalid},
		{"a held apply phase that ended", job.PhaseApply, 1, 7, false, true, 0, 0, job.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clock := time.UnixMilli(testClockMs).UTC()
			j := testJob(testUnit(t), clock)
			j.Phases[0] = testPhase(tc.kind, "")
			j.Phases[0].Claims, j.Phases[0].HeldToken = tc.claims, tc.held

			if tc.finished {
				j.Phases[0].FinishedAt = clock
			}

			if tc.begun {
				j.Phases[0].Steps = []job.StepRecord{{
					Name: "apply", Token: 1, ExitCode: 0, StartedAt: clock, FinishedAt: time.Time{}, Log: nil,
					Earlier: nil, CleanupMode: "", RunAs: nil,
				}}
			}

			tx := newFakeTx(clock)
			tx.put(t, &j)

			c := changeOf(j.ID, j.Version, job.EventDispatch)
			c.Dispatch = &durable.StartRequest{
				Key: job.PhaseKey(j.ID, 0), Kind: job.RunnerKind("ci"), Version: job.PhaseVersion, Input: nil,
			}

			s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

			_, err := s.Apply(t.Context(), c, testFence(), nil)
			if !errors.Is(err, tc.want) || len(tx.restarted) != tc.restarts || tc.want == nil && tx.last != tc.last {
				t.Fatalf("dispatch = %v with %d restarts, want %v and %d", err, len(tx.restarted), tc.want, tc.restarts)
			}
		})
	}
}
