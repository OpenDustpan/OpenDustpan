package access_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// housekeepingPrincipals returns the principal service whose guard is the
// access service, as the server wires it.
func housekeepingPrincipals(t *testing.T, f *fixture) *principal.Service {
	t.Helper()

	svc, err := principal.NewService(principal.Config{
		Store: f.store, Guard: f.svc, GroupReach: nil, Namespaces: nil, Tokens: nil,
		TempAdmins: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("new principal service: %v", err)
	}

	return svc
}

// principalDisabled reports whether the principal id is disabled.
func principalDisabled(t *testing.T, f *fixture, id string) bool {
	t.Helper()

	p, err := f.store.GetPrincipal(t.Context(), id)
	if err != nil {
		t.Fatalf("get principal %s: %v", id, err)
	}

	return !p.DisabledAt.IsZero()
}

// requireRefused checks that op, run for each caller, is refused with
// identity.ErrDenied.
func requireRefused(
	t *testing.T, what string, callers []identity.Principal, op func(caller identity.Principal) error,
) {
	t.Helper()

	for i := range callers {
		if err := op(callers[i]); !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("%s by %s = %v, want identity.ErrDenied", what, callers[i].Subject, err)
		}
	}
}

// TestHousekeepingPrincipalDisableNeedsManageAccess is the hostile table of the
// guard of DisablePrincipal and EnablePrincipal on a principal of the source
// builtin. The grant check of the builtin branch is the only access decision
// there, after the route: a caller without manage-access on every object of
// the grants is refused, and the principal keeps its state. A caller with
// manage-access on each object may disable and enable it.
func TestHousekeepingPrincipalDisableNeedsManageAccess(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	principals := housekeepingPrincipals(t, f)

	site := f.person(t, "site")
	f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())
	plain := f.person(t, "plain")

	account := f.person(t, "account")
	for _, name := range []string{"gamma", "delta"} {
		_, createErr := f.svc.CreateNamespace(
			t.Context(),
			testEntry(),
			account,
			housekeepingNamespace(namespace.Name(name)),
			access.CreateOptions{DefaultPlacement: false},
		)
		if createErr != nil {
			t.Fatalf("create namespace %s: %v", name, createErr)
		}
	}

	// One namespace only: manage-access on gamma, not on delta or @server.
	role, err := f.svc.CreateRole(t.Context(), testEntry(), admin(), access.RoleInput{
		Name: "gamma-access", Description: "", Actions: []identity.Action{identity.ActionNamespaceManageAccess},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	gamma := f.person(t, "gamma")
	f.grant(t, prn("gamma"), role.ID, identity.NamespaceObject("gamma"))

	refused := []identity.Principal{plain, gamma}

	for _, p := range principal.HousekeepingPurposes() {
		checkDisableAndEnable(t, &disableCase{f: f, principals: principals, site: site, refused: refused}, p.ID())
	}
}

// disableCase is what checkDisableAndEnable needs: the fixture, the principal
// service, the caller that succeeds and the callers that are refused.
type disableCase struct {
	f          *fixture
	principals *principal.Service
	site       identity.Principal
	refused    []identity.Principal
}

// checkDisableAndEnable runs the disable and the enable of the principal id:
// the refused callers are refused and the principal keeps its state, the site
// administrator succeeds.
func checkDisableAndEnable(t *testing.T, c *disableCase, id string) {
	t.Helper()

	requireRefused(t, "disable of "+id, c.refused, func(caller identity.Principal) error {
		return c.principals.DisablePrincipal(t.Context(), testEntry(), caller, id)
	})

	if principalDisabled(t, c.f, id) {
		t.Fatalf("principal %s is disabled after the refused disables", id)
	}

	if err := c.principals.DisablePrincipal(t.Context(), testEntry(), c.site, id); err != nil {
		t.Fatalf("disable of %s by the site administrator: %v", id, err)
	}

	if !principalDisabled(t, c.f, id) {
		t.Fatalf("principal %s is not disabled after the disable by the site administrator", id)
	}

	requireRefused(t, "enable of "+id, c.refused, func(caller identity.Principal) error {
		return c.principals.EnablePrincipal(t.Context(), testEntry(), caller, id)
	})

	if !principalDisabled(t, c.f, id) {
		t.Fatalf("principal %s is enabled after the refused enables", id)
	}

	if err := c.principals.EnablePrincipal(t.Context(), testEntry(), c.site, id); err != nil {
		t.Fatalf("enable of %s by the site administrator: %v", id, err)
	}

	if principalDisabled(t, c.f, id) {
		t.Fatalf("principal %s is disabled after the enable by the site administrator", id)
	}
}

// errHolderRead is the error of the failed read of a grant holder.
var errHolderRead = errors.New("the read failed")

// failingSecondRead is a directory whose second read of the principal id
// fails: the first read is the one of CheckPrincipalGrants, the second is the
// read of the holder of a grant.
type failingSecondRead struct {
	access.Directory

	id    string
	calls *int
}

func (d failingSecondRead) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == d.id {
		*d.calls++
		if *d.calls > 1 {
			return principal.Principal{}, errHolderRead
		}
	}

	return d.Directory.GetPrincipal(ctx, id)
}

// TestGrantHolderReadFailureDenies proves that a failed read of the holder of
// a grant denies the check: a caller that holds every action of the grant is
// refused, so the check fails closed.
func TestGrantHolderReadFailureDenies(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	site := f.person(t, "site")
	f.grant(t, prn("site"), access.RoleSiteAdministrator, identity.ServerObject())

	f.person(t, "holder")
	f.grant(t, prn("holder"), access.RoleViewer, identity.NamespaceObject("acme"))

	calls := 0

	svc, err := access.NewService(access.ServiceConfig{
		Store: f.store, Directory: failingSecondRead{Directory: f.store, id: "prn-holder", calls: &calls},
		Namespaces: f.store, Authorizer: f.authz,
		Reach: access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store, Collections: nil, Units: f.store,
			Settings: access.FixedSettings(true),
			Now:      nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	if err := svc.CheckPrincipalGrants(t.Context(), site, "prn-holder"); err == nil {
		t.Fatal("a failed read of the grant holder: no error, want the check to deny")
	}

	if calls < 2 {
		t.Fatalf("reads of the holder = %d, want the read of the grant holder to run", calls)
	}
}
