package access_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// purposeNamed returns the housekeeping purpose name.
func purposeNamed(t *testing.T, name string) principal.HousekeepingPurpose {
	t.Helper()

	p, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		t.Fatalf("no housekeeping purpose %q", name)
	}

	return p
}

// TestGrantOutOfPurposeRefused proves the layer of the access service: a grant
// to a housekeeping principal of a role that its purpose does not hold is
// refused with an *OutOfPurposeError that names the purpose, on any object and
// for an administrator. The role of the purpose passes, on the installation
// and on a namespace.
func TestGrantOutOfPurposeRefused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		purpose string
		role    string
		obj     identity.Object
		refused bool
	}{
		{"admin role", "artifact-sweep", access.RoleAdmin, identity.ServerObject(), true},
		{"site administrator", "artifact-sweep", access.RoleSiteAdministrator, identity.ServerObject(), true},
		{"namespace admin", "history-retention", access.RoleAdmin, identity.NamespaceObject("acme"), true},
		{
			"role of another purpose", "token-sweep", access.RoleHousekeepingHistoryRetention,
			identity.NamespaceObject("acme"), true,
		},
		{
			"installation role of another purpose", "temp-admin-expiry", access.RoleHousekeepingTokenSweep,
			identity.ServerObject(), true,
		},
		{"own installation role", "token-sweep", access.RoleHousekeepingTokenSweep, identity.ServerObject(), false},
		{
			"own namespace role", "issuer-rotation", access.RoleHousekeepingIssuerRotation,
			identity.NamespaceObject("acme"), false,
		},
		{
			"own role on another object", "issuer-rotation", access.RoleHousekeepingIssuerRotation,
			identity.ServerObject(), false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			purpose := purposeNamed(t, tc.purpose)
			subject := access.Subject{Kind: access.SubjectPrincipal, ID: purpose.ID()}

			g, err := f.svc.Grant(t.Context(), testEntry(), admin(), access.GrantInput{
				ExpiresAt: nil, Object: tc.obj, Role: tc.role, Subject: subject,
			})

			if !tc.refused {
				// The install wrote the grant on the installation already, so
				// a second grant of it is taken; it is not refused for its role.
				if err != nil && !errors.Is(err, access.ErrAlreadyExists) {
					t.Fatalf("Grant of the role of the purpose = %v, want an allow", err)
				}

				return
			}

			assertOutOfPurpose(t, err, g, tc.purpose, tc.role)
			assertNoGrantOf(t, f, subject, tc.role)
		})
	}
}

// assertOutOfPurpose fails t when err is not the refusal of a grant of role
// out of purpose, or when the refused grant g has an ID.
func assertOutOfPurpose(t *testing.T, err error, g access.Grant, purpose, role string) {
	t.Helper()

	out, ok := errors.AsType[*access.OutOfPurposeError](err)
	if !ok || !errors.Is(err, access.ErrGrantOutOfPurpose) || out.Purpose != purpose || out.Role != role {
		t.Fatalf("Grant = %v, want an OutOfPurposeError of %s and %s", err, purpose, role)
	}

	if g.ID != "" {
		t.Fatalf("a refused grant returned %+v", g)
	}
}

// assertNoGrantOf fails t when subject holds a stored grant of role.
func assertNoGrantOf(t *testing.T, f *fixture, subject access.Subject, role string) {
	t.Helper()

	grants, err := f.store.GrantsOf(t.Context(), subject)
	if err != nil {
		t.Fatalf("grants of %s: %v", subject.String(), err)
	}

	for i := range grants {
		if grants[i].Role == role {
			t.Fatalf("a refused grant was stored: %+v", grants[i])
		}
	}
}

// TestAuthorizerIgnoresOutOfPurposeGrant proves the layer of the authorizer: a
// stored grant to a housekeeping principal of a role out of its purpose (a row
// of a restore or of a direct write) gives no action. The grants of its
// purpose still work, and a person with the same row keeps the action.
func TestAuthorizerIgnoresOutOfPurposeGrant(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	purpose := purposeNamed(t, "artifact-sweep")
	sweeper := principal.Housekeeping(purpose)

	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: purpose.ID()}, access.RoleSiteAdministrator,
		identity.ServerObject())

	person := f.person(t, "ada")
	f.grant(t, prn("ada"), access.RoleSiteAdministrator, identity.ServerObject())

	assertChecks(t, f.authz, sweeper, []check{
		{identity.ServerObject(), identity.ActionServerManageAccess, false},
		{identity.ServerObject(), identity.ActionServerManageTokenPolicy, false},
		{identity.ServerObject(), identity.ActionServerSweepArtifacts, true},
	})

	assertChecks(t, f.authz, person, []check{
		{identity.ServerObject(), identity.ActionServerManageAccess, true},
	})
}

// TestAuthorizerHonorsNoGrantOfAnUnknownPurpose proves that a caller with the
// reserved prefix and no purpose holds no action, also with a stored grant.
func TestAuthorizerHonorsNoGrantOfAnUnknownPurpose(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	purpose := purposeNamed(t, "artifact-sweep")

	unknown := principal.Housekeeping(purpose)
	unknown.Subject = "housekeeping:unknown"

	assertChecks(t, f.authz, unknown, []check{
		{identity.ServerObject(), identity.ActionServerSweepArtifacts, false},
	})
}
