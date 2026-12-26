package job_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// GrantsOn reads the grant again, but the request can still hold the old
// actions of its custom role. Keep the grant in place and edit the role.
func warmFollowsRole(t *testing.T, w *housekeepingWorld, x *followsFixture) (context.Context, func()) {
	t.Helper()
	fence, entry := storetest.GrantWrite(
		t,
		w.store,
		identity.NamespaceObject("acme"),
		x.now,
		principal.Ref(x.service.ID),
	)
	err := w.store.CreateNamespacePrincipal(t.Context(), x.service, fence, entry)
	if err != nil {
		t.Fatal(err)
	}
	in := access.RoleInput{
		Name:        "build",
		Description: "Build",
		Actions:     []identity.Action{identity.ActionUnitRead, job.ActionUnitRunPlan},
	}
	role, err := w.svc.CreateRole(t.Context(), grantEntry(), bootstrapAdmin(), in)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.svc.Grant(t.Context(), grantEntry(), bootstrapAdmin(), access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: role.ID,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: x.service.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := access.WithRequestCache(t.Context())
	p := actorOf(x.service.Subject).Principal
	p.Kind = identity.KindService
	p.Credential = identity.CredentialServer
	check := func(c context.Context) error {
		return w.authz.Authorize(c, p, job.ActionUnitRunPlan, x.unit.WithUnitID(""))
	}
	if err = check(ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, func() {
		in.Actions = []identity.Action{identity.ActionUnitRead}
		_, e := w.svc.UpdateRole(
			access.WithoutRequestCache(ctx),
			grantEntry(),
			bootstrapAdmin(),
			role.ID,
			in,
		)
		if e != nil {
			t.Fatal(e)
		}
		if check(ctx) != nil || !errors.Is(check(access.WithoutRequestCache(ctx)), identity.ErrDenied) {
			t.Fatal("expected only the cached role to allow a plan")
		}
	}
}

func TestFollowsCachedRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		planned, attempts int
	}{
		{"admission", 0, 0}, {"create", 1, 0}, {"retry", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newHousekeepingWorld(t, nil, "acme")
			var revoke func()
			var units followsUnits
			x := newFollows(t, func(c *job.ServiceConfig, r *rig) {
				c.Authorizer = w.authz
				switch tc.name {
				case "create":
					c.Fences = revokeAtFence{FenceSource: c.Fences, revoke: func() { revoke() }}
				case "retry":
					storeFails(job.ErrUnitBusy)(c, r)
				default:
					units.UnitResolver = c.Units
					c.Units = &units
				}
			})
			ctx, removePlan := warmFollowsRole(t, w, x)
			revoke = removePlan
			if tc.name == "admission" {
				revoke()
			}
			if tc.name == "retry" {
				x.store.onCreateFailure = revoke
			}
			x.refusedWithContext(ctx, t, tc.planned, tc.attempts)
			want := tc.planned + tc.attempts
			if units.reads != 0 || x.reads != want || len(x.ids.asked) != want {
				t.Fatal("read protected evidence after revocation")
			}
		})
	}
}
