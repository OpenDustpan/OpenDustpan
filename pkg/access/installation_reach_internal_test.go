package access

import (
	"context"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
)

// This file is in package access, not access_test, only because it calls the
// unexported functions confineInstallationGrants and operatorScope. The other
// tests of the reach are black-box.

// serverGrant returns a grant on the installation for the confine tests.
func serverGrant() Grant {
	return Grant{
		ExpiresAt: nil,
		CreatedAt: time.Unix(0, 0),
		Condition: nil,
		Object:    identity.ServerObject(),
		ID:        "grt-confine",
		Role:      RoleViewer,
		CreatedBy: "admin",
		Subject:   Subject{Kind: SubjectPrincipal, ID: "prn-holder"},
	}
}

// TestConfineInstallationGrantsDropsServerGrant proves the defense-in-depth
// guard: when the chain of a namespace object does not hold the
// installation, a grant on the installation is dropped, even if a store
// returned it. The case fails when confineInstallationGrants returns its
// input unchanged.
func TestConfineInstallationGrantsDropsServerGrant(t *testing.T) {
	t.Parallel()

	grants := []Grant{serverGrant()}

	chain := []identity.Object{identity.NamespaceObject("acme")}

	got := confineInstallationGrants(grants, chain)

	if len(got) != 0 {
		t.Fatalf("confineInstallationGrants = %d grants, want 0 (the @server grant must be dropped)", len(got))
	}
}

// TestConfineInstallationGrantsKeepsServerGrantWhenChainHoldsIt proves the
// guard keeps a grant on the installation when the chain holds the
// installation.
func TestConfineInstallationGrantsKeepsServerGrantWhenChainHoldsIt(t *testing.T) {
	t.Parallel()

	grants := []Grant{serverGrant()}

	chain := []identity.Object{identity.ServerObject(), identity.NamespaceObject("acme")}

	got := confineInstallationGrants(grants, chain)

	if len(got) != 1 {
		t.Fatalf("confineInstallationGrants = %d grants, want 1", len(got))
	}
}

type nilSettingsGrantReads struct{}

func (nilSettingsGrantReads) SubjectsOf(_ context.Context, _ string) ([]Subject, error) {
	return nil, nil
}

func (nilSettingsGrantReads) GrantsOn(_ context.Context, _ []Subject, _ []identity.Object) ([]Grant, error) {
	return nil, nil
}

func (nilSettingsGrantReads) GrantsOf(_ context.Context, _ Subject) ([]Grant, error) {
	return nil, nil
}

func (nilSettingsGrantReads) GetRoles(_ context.Context, _ []string) ([]Role, error) {
	return nil, nil
}

func (nilSettingsGrantReads) RoleGrantedBelowInstallation(_ context.Context, _ string) (bool, error) {
	return false, nil
}

func (nilSettingsGrantReads) RoleGrantedOnPrincipal(_ context.Context, _ string) (bool, error) {
	return false, nil
}

func (nilSettingsGrantReads) UnitCollectionID(_ context.Context, _ string) (string, bool, error) {
	return "", false, nil
}

// TestInstallationReachActionScopes proves that each action of the families
// has one scope: the operator scope holds each operator action and the
// administration actions that act on the installation as a whole, and no other
// action. The list below is that table. An action that moves to the other
// side fails this test.
func TestInstallationReachActionScopes(t *testing.T) {
	t.Parallel()

	operatorAdministration := []identity.Action{
		identity.ActionServerReadPrincipals, identity.ActionServerManagePrincipals,
		identity.ActionServerManageAccess, identity.ActionServerReadAccess,
		identity.ActionServerCreateNamespace, identity.ActionServerDisableAuditChain,
		identity.ActionServerReadTokens, identity.ActionServerManageTokens,
		identity.Action("server:manage-service-tokens"),
		identity.ActionServerRestoreAccess, identity.ActionInstallationGrantGateBreaker,
	}

	families := []Family{FamilyOperator, FamilyAdministration, FamilyData, FamilyDelegation}

	for _, family := range families {
		for _, action := range Actions(family) {
			want := family == FamilyOperator || slices.Contains(operatorAdministration, action)

			if got := operatorScope(action); got != want {
				t.Errorf("operatorScope(%s) = %t, want %t (family %s)", action, got, want, family)
			}
		}
	}

	for _, action := range operatorAdministration {
		if family, known := FamilyOf(action); !known || family != FamilyAdministration {
			t.Errorf("%s is listed as operator scope, but its family is %q, %t", action, family, known)
		}
	}
}

// TestWithinCopiesSettingsPort proves that the authorizer copy that a write
// check uses keeps the settings port of the Service. A nil port reads the
// default reach setting, true. A fixed port with false must keep its value
// after the copy, so the write check denies the same way the request does.
func TestWithinCopiesSettingsPort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		settings Settings
		want     bool
	}{
		{name: "nil port reads the default", settings: nil, want: true},
		{name: "fixed false port keeps false", settings: FixedSettings(false), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc := &Service{
				store: nil, directory: nil, namespaces: nil,
				authz: &Authorizer{
					store: nil, callers: nil, collections: nil, units: nil, principals: nil,
					profiles: nil, settings: tc.settings, now: nil, chains: nil,
				},
				reach: ReachConfig{
					Grants: nil, Roles: nil, Units: nil, Collections: nil, Callers: nil, Principals: nil, Settings: nil,
					Now: nil, profiles: nil,
				},
				now: nil, newID: nil, bootstrap: nil, settings: nil, limits: nil,
				holder: nil, accessLimits: nil, trustFresh: freshstep.Guard{},
			}
			obj := identity.NamespaceObject("acme")
			// within returns no error: it always returns a copy of the Service.
			gotSvc, _ := svc.within(context.Background(), nilSettingsGrantReads{}, obj, []identity.Object{obj})

			reaches, err := gotSvc.authz.GrantsReachNamespaces(context.Background())
			if err != nil {
				t.Fatalf("GrantsReachNamespaces: %v", err)
			}
			if reaches != tc.want {
				t.Fatalf("GrantsReachNamespaces of the copy = %t, want %t", reaches, tc.want)
			}
		})
	}
}
