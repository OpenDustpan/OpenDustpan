package dustpan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestApprovalDispatchesWithoutTheSchedule proves that the job service of the
// server dispatches a job at the approval that opens its last gate. No reconcile
// runs in this test.
//
// Removal test: leave DispatchQueued of the job service nil, and the job stays
// queued.
func TestApprovalDispatchesWithoutTheSchedule(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)

	// The store checks the age of the plan on its own clock.
	planned, err := env.store.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("clock of the store: %v", err)
	}

	j := queuedApplyWith(t, &env, func(j *job.Job) {
		var approval job.Gate

		approval.Type, approval.Approvals = job.GateApproval, 1

		plan := &j.Phases[0]
		plan.Plan = &job.PlanRef{
			ID: "pln-1", ItemKey: secret.NewItemKeyID(), Parts: []job.PlanPart{
				{
					Kind:       job.OutputPlanApply,
					Size:       1,
					SHA256:     strings.Repeat("a", 64),
					Secret:     true,
					StoredSize: 0,
					StoredMD5:  "",
				},
			}, StateVersion: "", CreatedAt: planned, ExpiresAt: time.Time{}, RedactedAt: time.Time{},
		}
		j.State, j.Phases[1].Gates = job.StateAwaitingApproval, []job.Gate{approval}
	})

	svc, err := newJobService(env.svc, env.cfg)
	if err != nil || svc == nil {
		t.Fatalf("newJobService = %v, %v, want a service", svc, err)
	}

	createPrincipals(t, env.store, planned, "carol")
	approver := driftActor()
	approver.Principal.Subject = "carol"
	approver.Principal.Kind = identity.KindPerson
	approver.Principal.Credential = identity.CredentialSession

	_, err = svc.Approve(t.Context(), approver, j.ID, job.VerdictApprove, j.Phases[0].Plan.Binding(), "")
	if err != nil {
		t.Fatalf("Approve = %v", err)
	}

	got, err := env.cfg.jobStore.Get(t.Context(), j.ID)
	if err != nil || got.State != job.StateDispatched || got.Phases[1].Operation == "" {
		t.Fatalf("job after the approval = %s, %q, %v, want a dispatched apply", got.State, got.Reason, err)
	}
}

var errDispatchTest = errors.New("the dispatch is broken")

// TestApprovalDispatchHasItsOwnContext proves that the dispatch at an approval has a
// live context with a time limit, and that its error reaches the caller.
func TestApprovalDispatchHasItsOwnContext(t *testing.T) {
	t.Parallel()

	err := approvalDispatch{dispatch: func(ctx context.Context, id job.ID) error {
		if _, bounded := ctx.Deadline(); !bounded || ctx.Err() != nil || id != "job-1" {
			t.Errorf("dispatch of %s with limit %v and context error %v", id, bounded, ctx.Err())
		}

		return errDispatchTest
	}}.run("job-1")
	if !errors.Is(err, errDispatchTest) {
		t.Fatalf("dispatch = %v, want the error of the dispatch", err)
	}
}
