package trigger_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type dispatchGrants struct {
	access.Store
	access.PrincipalNamespaces

	service principal.Principal
	grants  map[string]access.Grant
	role    access.Role
	reads   string
}

func (g *dispatchGrants) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	if id != g.service.ID {
		return principal.Principal{}, principal.ErrNotFound
	}
	return g.service, nil
}

func (g *dispatchGrants) SubjectsOf(_ context.Context, subject string) ([]access.Subject, error) {
	g.reads += " subjects"
	if subject != g.service.Subject {
		return nil, nil
	}
	return []access.Subject{{Kind: access.SubjectPrincipal, ID: g.service.ID}}, nil
}

func (g *dispatchGrants) GrantsOn(
	_ context.Context,
	subjects []access.Subject,
	objects []identity.Object,
) ([]access.Grant, error) {
	for i := range objects {
		obj := &objects[i]
		if obj.IsUnit() {
			g.reads += " " + obj.UnitID()
			if grant, ok := g.grants[obj.UnitID()]; ok && slices.Contains(subjects, grant.Subject) &&
				grant.Object == *obj {
				return []access.Grant{grant}, nil
			}
		}
	}
	return nil, nil
}

func (g *dispatchGrants) GetRoles(_ context.Context, ids []string) ([]access.Role, error) {
	g.reads += " role"
	if slices.Contains(ids, g.role.ID) {
		return []access.Role{g.role}, nil
	}
	return nil, nil
}

func TestFollowsDispatchRevocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ change, trace, reads string }{
		{"current", " final prn-ci b plan a read prn-ci final", " subjects b subjects a role"},
		{"remove target grant", " final prn-ci b plan", " subjects b"},
		{"remove source read", " final prn-ci b plan a read", " subjects b subjects a role"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			t.Parallel()
			g := new(dispatchGrants)
			checkDispatch(t, tc.change, tc.trace, func(p *dispatchProbe) context.Context {
				return g.prime(t, p)
			})
			if g.reads != tc.reads {
				t.Fatalf("dispatch reads %q, want %q", g.reads, tc.reads)
			}
		})
	}
}

func (g *dispatchGrants) prime(t *testing.T, p *dispatchProbe) context.Context {
	t.Helper()
	g.service = p.p
	g.role.ID = "role-source"
	g.role.Actions = []identity.Action{identity.ActionUnitRead}
	g.grants = make(map[string]access.Grant)
	auth, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store:       g,
		Callers:     g,
		Collections: nil,
		Units:       nil,
		Principals:  g,
		Now:         func() time.Time { return time.UnixMilli(1800000000000) },
	})
	if err != nil {
		t.Fatal(err)
	}
	p.auth = auth
	ctx := access.WithRequestCache(t.Context())
	var actor identity.Principal
	actor.Subject, actor.DisplayName = g.service.Subject, g.service.DisplayName
	actor.Kind, actor.Credential = identity.KindService, identity.CredentialServer
	target := g.grant(t, p, "b", access.RolePlanner)
	source := g.grant(t, p, "a", g.role.ID)
	if err = auth.Authorize(ctx, actor, trigger.StartAction, target); err != nil {
		t.Fatal(err)
	}
	if err = auth.Authorize(ctx, actor, identity.ActionUnitRead, source); err != nil {
		t.Fatal(err)
	}
	switch p.mode {
	case "remove target grant":
		delete(g.grants, "b")
	case "remove source read":
		// Replace the slice so the request still holds the old role.
		g.role.Actions = []identity.Action{trigger.StartAction}
		if err = auth.Authorize(ctx, actor, identity.ActionUnitRead, source); err != nil {
			t.Fatalf("cached role lost read before dispatch: %v", err)
		}
	default:
		// Keep both grants.
	}
	g.reads, p.trace = "", ""
	return ctx
}

func (g *dispatchGrants) grant(t *testing.T, p *dispatchProbe, id, role string) identity.Object {
	t.Helper()
	obj, err := p.Object(t.Context(), unit(id))
	if err != nil {
		t.Fatal(err)
	}
	var grant access.Grant
	grant.Subject = access.Subject{Kind: access.SubjectPrincipal, ID: g.service.ID}
	grant.Object, grant.Role, grant.ID = obj, role, "grant-"+id
	g.grants[id] = grant
	return obj
}
