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

// TestDispatchRestartsOnlyAPlanPhase proves that the store itself starts the
// ended operation of a plan phase again, and never one of a phase that changes
// resources. The row of the last case is damaged: no event gives it.
func TestDispatchRestartsOnlyAPlanPhase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		kind     job.PhaseKind
		claims   int
		restarts int
		want     error
	}{
		{"a plan phase with no claim", job.PhasePlan, 0, 0, nil},
		{"a plan phase after a replan", job.PhasePlan, 1, 1, nil},
		{"an apply phase with no claim", job.PhaseApply, 0, 0, nil},
		{"an apply phase that had a claim", job.PhaseApply, 1, 0, job.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clock := time.UnixMilli(testClockMs).UTC()
			j := testJob(testUnit(t), clock)
			j.Phases[0] = testPhase(tc.kind, "")
			j.Phases[0].Claims = tc.claims

			tx := newFakeTx(clock)
			tx.put(t, &j)

			c := changeOf(j.ID, j.Version, job.EventDispatch)
			c.Dispatch = &durable.StartRequest{
				Key: job.PhaseKey(j.ID, 0), Kind: job.RunnerKind("ci"), Version: job.PhaseVersion, Input: nil,
			}

			s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

			_, err := s.Apply(t.Context(), c, testFence(), nil)
			if !errors.Is(err, tc.want) || len(tx.restarted) != tc.restarts {
				t.Fatalf("dispatch = %v with %d restarts, want %v and %d", err, len(tx.restarted), tc.want, tc.restarts)
			}
		})
	}
}
