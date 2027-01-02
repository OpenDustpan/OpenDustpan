package dustpan

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// The proof fits the original session window. Narrow it after the job
// service starts. A fresh retry fills one of two places and starts no work.
func TestDestroyApprovalAfterWindowChange(t *testing.T) {
	t.Parallel()
	onEachRenameStore(t, checkDestroyWindowChange)
}

func checkDestroyWindowChange(t *testing.T, e *renameEnv) {
	t.Helper()
	ctx := t.Context()
	e.cfg.settingsConfig.static = settingtest.StaticMap{setting.SettingFreshAuthEnabled: settingtest.File("true")}
	e.svc.gates = e.svc.stateWrite.svc
	var logRef job.LogRef
	j := artifactRouteJobValue(t, e.ns.Name, logRef)
	j.Spec.Operation, j.Spec.Unit, j.State = job.OperationDestroy, e.unit, job.StateAwaitingApproval
	var approval job.Gate
	approval.Type, approval.Approvals = job.GateApproval, 2
	j.Phases[0].Kind, j.Phases[0].Gates = job.PhaseApply, []job.Gate{approval}
	stored, _, err := e.cfg.jobStore.Create(ctx, j, nil, e.ns.Fence(), nil)
	if err != nil {
		t.Fatal(err)
	}
	at := stored.CreatedAt
	e.cfg.now = func() time.Time { return at }
	createPrincipals(t, e.store, at, "bo")
	svc, err := newJobService(e.svc, e.cfg)
	if err != nil || svc == nil {
		t.Fatalf("newJobService: %v", err)
	}
	narrowDestroyWindow(t, e.cfg, at)

	var a job.Actor
	a.Principal.Subject, a.Principal.Kind, a.Principal.Credential = "bo", identity.KindPerson, identity.CredentialSession
	a.ConfirmAuth, a.AuthAt = job.ConfirmAuthMFA, at.Add(-2*time.Minute)
	var binding job.PlanBinding
	_, err = svc.Approve(ctx, a, j.ID, job.VerdictApprove, binding, "")
	if !errors.Is(err, job.ErrAuthStale) {
		t.Fatalf("old step: %v, want ErrAuthStale", err)
	}
	got, err := e.cfg.jobStore.Get(ctx, j.ID)
	if err != nil || got.Version != stored.Version || len(got.Phases[0].Approvals) != 0 {
		t.Fatalf("refusal changed the job: %v", err)
	}
	a.AuthAt = at
	got, err = svc.Approve(ctx, a, j.ID, job.VerdictApprove, binding, "")
	if err != nil || got.State != job.StateAwaitingApproval || len(got.Phases[0].Approvals) != 1 {
		t.Fatalf("fresh retry: %v, want one signature and a waiting job", err)
	}
}

func narrowDestroyWindow(t *testing.T, cfg *settings, at time.Time) {
	t.Helper()
	policies, err := newSessionPolicyService(cfg)
	if err != nil || policies == nil {
		t.Fatalf("newSessionPolicyService: %v", err)
	}
	window := time.Minute
	_, err = policies.SetPolicy(
		t.Context(),
		wiringEntry(at, session.PolicyRef),
		session.PolicyChange{Idle: nil, MaxLength: nil, FreshAuth: &window},
	)
	if err != nil {
		t.Fatal(err)
	}
}
