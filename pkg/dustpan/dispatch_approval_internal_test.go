package dustpan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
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

	got := approvedByService(t, gate.ResultAllow)
	if got.State != job.StateDispatched || got.Phases[1].Operation == "" {
		t.Fatalf("job after the approval = %s, %q, want a dispatched apply", got.State, got.Reason)
	}
}

// TestLastApprovalNeedsThePlanDecision proves that the approval that opens the last
// gate dispatches no apply whose plan the gates did not allow. The approval stays.
//
// Removal test: leave out the check of the plan decision in the reconcile.
func TestLastApprovalNeedsThePlanDecision(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		result gate.Result
		state  job.State
		wait   job.WaitReason
	}{
		"no decision": {"", job.StateQueued, job.WaitPlanGates},
		"a deny":      {gate.ResultDeny, job.StateFailed, job.WaitNone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := approvedByService(t, tc.result)
			if got.State != tc.state || got.Wait != tc.wait || got.Phases[1].Operation != "" {
				t.Fatalf("job after the approval = %s, wait %q, operation %q, want %s, wait %q and no operation",
					got.State, got.Wait, got.Phases[1].Operation, tc.state, tc.wait)
			}

			if n := len(got.Phases[1].Approvals); n != 1 {
				t.Fatalf("approvals = %d, want the stored one", n)
			}
		})
	}
}

// TestLastApprovalNeedsTheStartAfterAWarn proves that an approval is not the start that
// a warn needs: the job dispatches at its last approval only when a person started the
// apply for this decision.
func TestLastApprovalNeedsTheStartAfterAWarn(t *testing.T) {
	t.Parallel()

	startOf := func(record gate.RecordID) func(*job.PlanDecision) {
		return func(d *job.PlanDecision) {
			if record == "" {
				record = d.Record
			}

			d.Start = &job.PlanStart{Decision: record, Subject: "bo", PrincipalID: "prn-bo", At: d.At}
		}
	}

	for name, tc := range map[string]struct {
		edit  func(*job.PlanDecision)
		state job.State
		wait  job.WaitReason
	}{
		"no start":                   {func(*job.PlanDecision) {}, job.StateQueued, job.WaitPlanGates},
		"a start for another record": {startOf(gate.NewRecordID()), job.StateQueued, job.WaitPlanGates},
		"a start for this decision":  {startOf(""), job.StateDispatched, job.WaitNone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := approvedByService(t, gate.ResultWarn, tc.edit)
			if got.State != tc.state || got.Wait != tc.wait {
				t.Fatalf("job after the approval = %s, wait %q, want %s, wait %q",
					got.State, got.Wait, tc.state, tc.wait)
			}
		})
	}
}

// approvedByService stores an apply job that waits for one approval, approves it
// through the job service of the server, and returns the stored job. The gates gave its
// plan the result, or no decision when result is empty, and edit changes the decision
// before the store gets it. No reconcile runs.
func approvedByService(t *testing.T, result gate.Result, edit ...func(*job.PlanDecision)) job.Job {
	t.Helper()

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

		if result != "" {
			var decided job.PlanDecision

			decided.Record, decided.Result = gate.NewRecordID(), result
			decided.Plan, decided.At = plan.Plan.Binding(), planned

			for _, change := range edit {
				change(&decided)
			}

			j.Phases[1].Decision = &decided
		}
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
	if err != nil {
		t.Fatalf("read the job: %v", err)
	}

	return got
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
