package job_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// groupPlannerWorld stores the person ada as the only member of the group
// grp-planners, and grants the planner role on acme to the group only.
func groupPlannerWorld(t *testing.T) *housekeepingWorld {
	t.Helper()
	w := newHousekeepingWorld(t, nil, "acme")
	at := time.Unix(0, 0)
	person := principal.Principal{
		CreatedAt: at, UpdatedAt: at, ID: "prn-ada", Subject: "ada", DisplayName: "ada",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: false, DisabledAt: time.Time{},
	}
	err := w.store.CreatePrincipal(t.Context(), person, storetest.ServerChange(at, "principal:prn-ada"))
	if err != nil {
		t.Fatal(err)
	}
	grp := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-planners", Name: "planners", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	err = w.store.CreateGroup(t.Context(), grp, storetest.ServerChange(at, "group:grp-planners"))
	if err != nil {
		t.Fatal(err)
	}
	mem := principal.Membership{
		AddedAt: at, SuspendedAt: time.Time{}, GroupID: "grp-planners", PrincipalID: "prn-ada",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
		Pinned: false,
	}
	allow := principal.MemberCheck(func(context.Context, principal.GroupReads) error { return nil })
	err = w.store.AddMember(t.Context(), mem, storetest.ServerChange(at, "group:grp-planners"), allow, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.svc.Grant(t.Context(), grantEntry(), bootstrapAdmin(), access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: access.RolePlanner,
		Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-planners"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// The namespace check of the request keeps the groups of the caller in the
// request cache. A membership that ends while the service prepares the write
// must stop the start: the last check must read the groups again.
func TestPlannerGroupRemovedBeforeCreate(t *testing.T) {
	t.Parallel()
	w := groupPlannerWorld(t)
	r := newRig(t, func(cfg *job.ServiceConfig, fixture *rig) {
		cfg.Authorizer = w.authz
		cfg.Principals = dustpan.NewJobApprovalReaders(w.store).Principals
		cfg.Fences = revokeAtFence{FenceSource: cfg.Fences, revoke: func() {
			entry := storetest.ServerChange(fixture.now, "group:grp-planners")
			if err := w.store.RemoveMember(t.Context(), "grp-planners", "prn-ada", entry); err != nil {
				t.Fatal(err)
			}
		}}
	})
	rec := plannerPost(t, plannerHandler(t, w, r, r.svc), "plan")
	if rec.Code != http.StatusForbidden || r.planner.calls != 1 || len(r.store.creates) != 0 {
		t.Fatalf("status %d, plans %d, writes %d", rec.Code, r.planner.calls, len(r.store.creates))
	}
	checkPlannerResponse(t, rec, "unit:run-plan")
	checkPlannerAudit(t, w, "unit:run-plan")
}
