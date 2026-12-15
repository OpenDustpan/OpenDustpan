package accesstest

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// RunDelegationOneConnection checks that both the installation permission
// and the cover of the service principal can be checked on the write connection.
func RunDelegationOneConnection(t *testing.T, store access.Store, settings setting.Store) {
	t.Helper()
	s := reachStores(t, store)
	caller := seedPrincipal(t, s, "prn-acct", "acct")
	mustCreatePerson(t, s, "prn-bob", "bob")
	mustCreateService(t, s, "prn-svc", "svc")
	group := mustCreateMemberGroup(t, s, "grp-ops", "ops", "prn-acct")
	server := identity.ServerObject()
	mustCreateGrant(
		t,
		s,
		newGrant(GrantID("acct"), principalSubject("prn-acct"), access.RoleAccountAdministrator, server),
	)
	mustCreateGrant(t, s, newGrant(GrantID("svc"), principalSubject("prn-svc"), access.RoleViewer, server))

	registry, err := setting.NewRegistry(access.SettingDeclarations())
	if err != nil {
		t.Fatal(err)
	}
	reach := reachConfig(s)
	reach.Settings = setting.NewService(settings, registry, nil, nil, nil)
	authz := installationAuthorizer(t, s, true).WithSettingsPort(reach.Settings)
	svc, err := access.NewService(access.ServiceConfig{
		Store: s, Directory: s, Namespaces: s, Authorizer: authz, Reach: reach,
		Now: nil, NewID: nil, BootstrapAdmins: nil, Settings: reach.Settings, LimitGroups: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	// A statement timeout cannot cancel a wait for a pool connection.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = svc.Grant(ctx, entry(), caller, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc"),
		Role:      access.RoleTokenManager,
		Subject:   group,
	})
	if err != nil {
		t.Fatalf("delegate token management: %v", err)
	}

	member := principal.Membership{
		AddedAt: at(2), SuspendedAt: time.Time{}, GroupID: group.ID, PrincipalID: "prn-bob",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	check := svc.GroupReachCheck(ctx, caller, group.ID)
	if err := s.AddMember(ctx, member, entry(), check, nil); err != nil {
		t.Fatalf("add a member to the group with the delegation grant: %v", err)
	}
}
