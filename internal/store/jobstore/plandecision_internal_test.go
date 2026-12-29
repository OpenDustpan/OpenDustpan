package jobstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestClaimRefusesAnUndecidedApply sends a dispatched apply job, as a restore
// or another version can store it, directly to the claim. The claim refuses it
// before it reads or writes, as if the check of the dispatch was not there.
func TestClaimRefusesAnUndecidedApply(t *testing.T) {
	t.Parallel()

	at := time.Unix(1_790_000_000, 0).UTC()

	var plan job.PlanRef

	plan.ID, plan.StateVersion = "pln-1", "7"

	decision := func(result gate.Result, plan job.PlanBinding) *job.PlanDecision {
		return &job.PlanDecision{Record: gate.NewRecordID(), Result: result, Plan: plan, At: at, Start: nil}
	}

	other := plan.Binding()
	other.StateVersion = "8"

	for _, tc := range []struct {
		name     string
		decision *job.PlanDecision
		want     error
	}{
		{"none", nil, job.ErrPlanUndecided},
		{"deny", decision(gate.ResultDeny, plan.Binding()), job.ErrPlanDenied},
		{"another plan", decision(gate.ResultAllow, other), job.ErrPlanUndecided},
		{"allow", decision(gate.ResultAllow, plan.Binding()), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				j job.Job
				c job.Change
			)

			j.Current, j.State, j.Phases = 1, job.StateRunning, make([]job.Phase, 2)
			j.Phases[0].Kind, j.Phases[0].Plan = job.PhasePlan, &plan
			j.Phases[1].Kind, j.Phases[1].Decision = job.PhaseApply, tc.decision
			c.Executor = "runner-1"

			// Only an allowed plan may reach the lock and freeze reads.
			var tx Tx
			if tc.want == nil {
				tx = unlockedClaimTx{Tx: nil}
			}

			err := claim(t.Context(), tx, &j, &c, at)
			if !errors.Is(err, tc.want) {
				t.Fatalf("claim = %v, want %v", err, tc.want)
			}

			if claimed := j.Phases[1].Claims == 1; claimed != (tc.want == nil) {
				t.Fatalf("claims = %d after %v", j.Phases[1].Claims, err)
			}
		})
	}
}

// unlockedClaimTx lets an allowed claim see no lock or freeze.
type unlockedClaimTx struct{ Tx }

func (unlockedClaimTx) CoveringLocks(context.Context, namespace.Name, string) ([]manuallock.Lock, error) {
	return nil, nil
}

func (unlockedClaimTx) ActiveFreeze(context.Context, namespace.Name, time.Time) (string, bool, error) {
	return "", false, nil
}
