package access_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestHousekeepingPrincipalGroupGrants proves that the Authorizer gives no
// action of a group to a housekeeping principal, though the subjects of the
// caller name a group: a membership from any source, for example a planted
// row, gives the principal nothing past the grants of its purpose.
func TestHousekeepingPrincipalGroupGrants(t *testing.T) {
	t.Parallel()

	purpose, ok := principal.HousekeepingPurposeNamed("token-sweep")
	if !ok {
		t.Fatal("no purpose token-sweep")
	}

	f := newFixture(t)
	team := f.group(t, "team")
	f.grant(t, team, access.RoleSiteAdministrator, identity.ServerObject())

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: f.store, Callers: groupCallers{Callers: f.store, subject: purpose.Subject(), group: team.ID},
		Collections: f.units, Units: f.store, Principals: f.store,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	assertChecks(t, authz, principal.Housekeeping(purpose), []check{
		{identity.ServerObject(), identity.ActionServerBackup, false},
	})

	scope, err := authz.ListObjects(t.Context(), principal.Housekeeping(purpose), identity.ActionServerBackup)
	if err != nil {
		t.Fatalf("list objects: %v", err)
	}

	if !scope.IsEmpty() {
		t.Fatalf("scope = %+v, want no object", scope)
	}
}
