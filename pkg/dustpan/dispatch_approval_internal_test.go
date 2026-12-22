package dustpan

import (
	"strings"
	"testing"
	"time"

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
			}, StateVersion: "", CreatedAt: time.Now().UTC(), ExpiresAt: time.Time{}, RedactedAt: time.Time{},
		}
		j.State, j.Phases[1].Gates = job.StateAwaitingApproval, []job.Gate{approval}
	})

	svc, err := newJobService(env.svc, env.cfg)
	if err != nil || svc == nil {
		t.Fatalf("newJobService = %v, %v, want a service", svc, err)
	}

	approver := driftActor()
	approver.Principal.Subject = "carol"

	_, err = svc.Approve(t.Context(), approver, j.ID, job.VerdictApprove, j.Phases[0].Plan.Binding(), "")
	if err != nil {
		t.Fatalf("Approve = %v", err)
	}

	got, err := env.cfg.jobStore.Get(t.Context(), j.ID)
	if err != nil || got.State != job.StateDispatched || got.Phases[1].Operation == "" {
		t.Fatalf("job after the approval = %s, %q, %v, want a dispatched apply", got.State, got.Reason, err)
	}
}
