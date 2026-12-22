package job_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func plannerWorld(t *testing.T) *housekeepingWorld {
	t.Helper()
	w := newHousekeepingWorld(t, nil, "acme")
	at := time.Unix(0, 0)
	person := principal.Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		ID:          "prn-ada",
		Subject:     "ada",
		DisplayName: "ada",
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
		DisabledAt:  time.Time{},
	}
	createErr := w.store.CreatePrincipal(
		t.Context(),
		person,
		storetest.ServerChange(at, "principal:prn-ada"),
	)
	if createErr != nil {
		t.Fatal(createErr)
	}
	_, err := w.svc.Grant(t.Context(), grantEntry(), bootstrapAdmin(), access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: access.RolePlanner,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: person.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

type revokeAtFence struct {
	job.FenceSource

	revoke func()
}

func (d revokeAtFence) Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	d.revoke()
	return d.FenceSource.Fence(ctx, ns)
}

func TestPlanAsPlannerStartsJob(t *testing.T) {
	t.Parallel()
	w := plannerWorld(t)
	r := newRig(t, func(cfg *job.ServiceConfig, _ *rig) { cfg.Authorizer = w.authz })
	j, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("plan"))
	if err != nil || !created || j.StartedBy != "ada" || j.Spec.Operation != job.OperationPlan ||
		len(r.store.creates) != 1 {
		t.Fatalf("plan created %v, error %v, writes %d", created, err, len(r.store.creates))
	}
	checkPlanStored(t, &r.store.creates[0])

	// The same grant must still hold after the policy decision.
	stale := newRig(t, func(cfg *job.ServiceConfig, _ *rig) {
		cfg.Authorizer = w.authz
		cfg.Fences = revokeAtFence{
			FenceSource: cfg.Fences,
			revoke:      func() { w.revoke(t, identity.NamespaceObject("acme"), access.RolePlanner) },
		}
	})
	got, wrote, startErr := stale.svc.StartOnce(
		access.WithRequestCache(t.Context()),
		actorOf("ada"),
		stale.plan("stale"),
	)
	if !errors.Is(startErr, identity.ErrDenied) || wrote || got.ID != "" || len(stale.store.creates) != 0 {
		t.Fatalf("revoked plan created %v, error %v, writes %d", wrote, startErr, len(stale.store.creates))
	}
}

func TestApplyAsPlannerGives403(t *testing.T) {
	t.Parallel()
	checkPlannerDenied(t, job.OperationApply, identity.ActionUnitRunApply)
}

func TestDestroyAsPlannerGives403(t *testing.T) {
	t.Parallel()
	checkPlannerDenied(t, job.OperationDestroy, identity.ActionUnitRunDestroy)
}

func checkPlannerDenied(t *testing.T, op job.Operation, action identity.Action) {
	t.Helper()
	w := plannerWorld(t)
	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Authorizer = w.authz
		cfg.Units = svcUnits{unit: r.unit, err: errPolicy, other: nil, byID: nil}
	})
	req := r.plan("key")
	req.Operation = op
	req.Unit = req.Unit.WithUnitID("")
	j, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	denied, ok := errors.AsType[*job.DeniedError](err)
	if created || !errors.Is(err, identity.ErrDenied) || !ok || denied.Action != action || denied.Object != req.Unit {
		t.Fatalf("start %s created %v, error %v, want denial of %s before unit lookup", op, created, err, action)
	}
	if j.ID != "" || r.planner.calls != 0 || len(r.store.creates) != 0 || len(r.store.applies) != 0 {
		t.Fatal("refusal returned a job, planned or wrote a change")
	}
}

// Revoke the grant after the dispatch attempt loses to a manual lock.
// The retry without dispatch must check the grant again.
func TestPlannerRetryAfterLock(t *testing.T) {
	t.Parallel()
	w := plannerWorld(t)
	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Authorizer = w.authz
		r.store.createErrs = []error{job.ErrLocked}
		r.store.onCreateFailure = func() {
			w.revoke(t, identity.NamespaceObject("acme"), access.RolePlanner)
		}
	})
	j, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("retry"))
	if created || j.ID != "" || !errors.Is(err, identity.ErrDenied) || len(r.store.creates) != 1 ||
		len(r.store.jobs) != 0 {
		t.Fatalf("retry created %v, attempts %d, error %v", created, len(r.store.creates), err)
	}
}

func TestPlannerWrongResolvedName(t *testing.T) {
	t.Parallel()
	w := plannerWorld(t)
	other := mustUnit("acme", "other").WithUnitID("unt-other")
	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Authorizer = w.authz
		cfg.Units = svcUnits{unit: r.unit, err: nil, other: &other, byID: nil}
	})
	j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("wrong-name"))
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("wrong unit: %v", err)
	}
	if j.ID != "" || r.planner.calls != 0 || len(r.store.creates) != 0 || len(r.store.applies) != 0 {
		t.Fatal("refusal returned a job, planned or wrote a change")
	}
}

func TestPlannerRetryWithAnotherStarterID(t *testing.T) {
	t.Parallel()
	w := plannerWorld(t)
	ids := &fakePrincipalIDs{id: "prn-ada", err: nil, asked: nil}
	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Authorizer = w.authz
		cfg.Principals = ids
		r.store.createErrs = []error{job.ErrLocked}
		r.store.onCreateFailure = func() { ids.id = "prn-replacement" }
	})
	j, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("replacement"))
	if created || j.ID != "" || !errors.Is(err, identity.ErrDenied) || len(r.store.creates) != 1 ||
		len(r.store.jobs) != 0 {
		t.Fatalf("replacement created %v, attempts %d, error %v", created, len(r.store.creates), err)
	}
}
