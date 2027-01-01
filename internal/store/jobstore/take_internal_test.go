package jobstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/wholeclaim"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// takeTx is a Tx with one state version. It fails the test when the take reaches
// the claims. Every other method panics on the nil embedded interface.
type takeTx struct {
	Tx

	t *testing.T
}

func (takeTx) StateVersion(context.Context, namespace.Name, string) (string, error) {
	return "sv-1", nil
}

func (x takeTx) WithUnitClaims(
	context.Context, namespace.Fence, string, func(tx workspace.ClaimTx) error,
) error {
	x.t.Error("the take reached the claims with a plan that the check refuses")

	return nil
}

// takeJob returns an apply job of a workspace that a runner takes, whose plan read
// the state version sv-1.
func takeJob(t *testing.T) *job.Job {
	t.Helper()

	unit, err := identity.UnitObject(toolOpenTofu, "acme", "web")
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	made := time.UnixMilli(1_700_000_000_000)

	var j job.Job

	j.ID, j.Spec.Unit, j.Current = "job-1", unit.WithUnitID("ws-1"), 1
	j.Phases = make([]job.Phase, 2)
	j.Phases[0].Kind, j.Phases[1].Kind = job.PhasePlan, job.PhaseApply
	j.Phases[0].Plan = &job.PlanRef{
		ID: "pln-1", ItemKey: secret.NewItemKeyID(), StateVersion: "sv-1", Parts: nil,
		CreatedAt: made, ExpiresAt: history.ExpiresAt(made, history.DefaultRetention), RedactedAt: time.Time{},
	}

	return &j
}

// TestTakeWorkspaceChecksThePlan proves that the take itself refuses a plan
// that is gone, that read another state version or that an approval does not name,
// before it reaches the claims.
func TestTakeWorkspaceChecksThePlan(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		mod  func(j *job.Job)
		want error
	}{
		{"no plan", func(j *job.Job) { j.Phases[0].Plan = nil }, job.ErrPlanStale},
		{"another state version", func(j *job.Job) { j.Phases[0].Plan.StateVersion = "sv-0" }, job.ErrPlanStale},
		{"an approval of another plan", func(j *job.Job) {
			var (
				a job.Approval
				b job.PlanBinding
			)

			b.Plan, a.Plan = "pln-0", &b
			j.Phases[1].Approvals = []job.Approval{a}
		}, job.ErrPlanChanged},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := takeJob(t)
			tt.mod(j)

			var c job.Change

			c.Event = job.EventClaim
			req := applyRequest{change: &c, fence: fenceOf("acme"), by: "", readFresh: nil}
			step := transition{from: job.StateDispatched, next: j, at: time.UnixMilli(1_700_000_001_000), by: ""}

			if err := takeWorkspace(t.Context(), takeTx{Tx: nil, t: t}, step, req); !errors.Is(err, tt.want) {
				t.Fatalf("takeWorkspace = %v, want %v", err, tt.want)
			}
		})
	}
}

// noClaimTx is a ClaimTx that the check under test never calls.
type noClaimTx struct{ workspace.ClaimTx }

// TestWholeClaimNeedsThePlan proves that no claim is asked for a plan phase with
// no plan, also when no other check ran.
func TestWholeClaimNeedsThePlan(t *testing.T) {
	t.Parallel()

	for name, mod := range map[string]func(j *job.Job){
		"no plan":         func(j *job.Job) { j.Phases[0].Plan = nil },
		"no ID of a plan": func(j *job.Job) { j.Phases[0].Plan.ID = "" },
	} {
		j := takeJob(t)
		mod(j)

		_, err := wholeClaimOf(
			t.Context(),
			noClaimTx{ClaimTx: nil},
			transition{from: "", next: j, at: time.Time{}, by: ""},
		)
		if !errors.Is(err, job.ErrPlanStale) || !errors.Is(err, job.ErrNoPlan) {
			t.Errorf("%s: wholeClaimOf = %v, want ErrPlanStale and ErrNoPlan", name, err)
		}
	}
}

// TestTakeError proves that each refusal of a claim reaches the claimer as the job
// error that decides what happens to the job.
func TestTakeError(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		err  error
		want error
	}{
		{"a claim of another holder", &wholeclaim.HeldError{Claim: "clm-1", Job: "", Holder: "pat"}, job.ErrUnitHeld},
		{"a lock", &wholeclaim.LockedError{Holder: "pat"}, job.ErrUnitHeld},
		{"another state version", &workspace.TouchedBaseError{Version: "sv-2"}, job.ErrPlanStale},
		{"a workspace that is gone", workspace.ErrNotFound, job.ErrUnitGone},
		{"an unknown encryption", wholeclaim.ErrEncryptionUnknown, job.ErrStateEncryptionUnknown},
		{"any other error", context.Canceled, context.Canceled},
	} {
		if err := takeError(tt.err); !errors.Is(err, tt.want) {
			t.Errorf("%s: takeError = %v, want %v", tt.name, err, tt.want)
		}
	}

	if err := takeError(nil); err != nil {
		t.Errorf("takeError(nil) = %v, want nil", err)
	}
}
