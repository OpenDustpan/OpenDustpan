package accesstest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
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
	reader := setting.NewService(settings, registry, nil, nil, nil)
	svc := delegationService(t, s, reader, reader)
	brokenAuthz := delegationService(t, s, failedReach{}, reader)
	brokenCover := delegationService(t, s, reader, failedReach{})

	// A statement timeout cannot cancel a wait for a pool connection.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	in := access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc"),
		Role:      access.RoleTokenManager,
		Subject:   group,
	}
	cached := access.WithRequestCache(ctx)
	if _, readErr := access.InstallationGrantsReachNamespaces(cached, reader); readErr != nil {
		t.Fatal(readErr)
	}
	before := len(auditEntries(t, s, audit.ServerScope))
	for _, broken := range []*access.Service{brokenAuthz, brokenCover} {
		_, err = broken.Grant(cached, entry(), caller, in)
		if !errors.Is(err, errReachRead) {
			t.Fatalf("grant: %v, want the settings error", err)
		}
		grants, readErr := s.GrantsOf(ctx, group)
		if readErr != nil || len(grants) != 0 {
			t.Fatalf("grants after refusal: %v, %v", grants, readErr)
		}
	}
	checkAuditCount(t, s, before)

	g, err := svc.Grant(ctx, entry(), caller, in)
	if err != nil {
		t.Fatalf("delegate token management: %v", err)
	}

	member := principal.Membership{
		AddedAt: at(2), SuspendedAt: time.Time{}, GroupID: group.ID, PrincipalID: "prn-bob",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	before = len(auditEntries(t, s, audit.ServerScope))
	checkRefusedMember(cached, t, s, member, brokenCover.GroupReachCheck(cached, caller, group.ID))
	checkRefusedRevokeAndConnect(cached, t, brokenAuthz, caller, g)
	checkAuditCount(t, s, before)

	check := svc.GroupReachCheck(ctx, caller, group.ID)
	if err := s.AddMember(ctx, member, entry(), check, nil); err != nil {
		t.Fatalf("add a member to the group with the delegation grant: %v", err)
	}
}

func checkRefusedMember(
	ctx context.Context,
	t *testing.T,
	s reachStore,
	member principal.Membership,
	check principal.MemberCheck,
) {
	t.Helper()
	err := s.AddMember(ctx, member, entry(), check, nil)
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errReachRead) {
		t.Fatalf("member add: %v, want denial with the settings error", err)
	}
	got, err := s.GetGroup(ctx, member.GroupID)
	if err != nil || got.MemberCount != 1 {
		t.Fatalf("group after refusal: %d members, %v", got.MemberCount, err)
	}
}

func checkRefusedRevokeAndConnect(
	ctx context.Context,
	t *testing.T,
	svc *access.Service,
	caller identity.Principal,
	g access.Grant,
) {
	t.Helper()
	if _, err := svc.Revoke(ctx, entry(), caller, g.Object, g.ID); !errors.Is(err, errReachRead) {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := svc.GetGrant(ctx, g.ID); err != nil {
		t.Fatalf("grant after refused revoke: %v", err)
	}
	grantCheck, err := svc.ConnectGrantCheck(ctx, caller, g)
	if grantCheck != nil || !errors.Is(err, errReachRead) {
		t.Fatalf("connect check: %v", err)
	}
}

func checkAuditCount(t *testing.T, s access.Store, want int) {
	t.Helper()
	if got := len(auditEntries(t, s, audit.ServerScope)); got != want {
		t.Fatalf("audit entries after refused writes: %d, want %d", got, want)
	}
}

var errReachRead = errors.New("reach setting unavailable")

type failedReach struct{}

func (failedReach) Effective(context.Context, setting.Scope, string) (setting.Item, error) {
	return setting.Item{}, errReachRead
}

func delegationService(t *testing.T, s reachStore, authorizer, cover access.Settings) *access.Service {
	t.Helper()
	reach := reachConfig(s)
	reach.Settings = cover
	authz := installationAuthorizer(t, s, true).WithSettingsPort(authorizer)
	svc, err := access.NewService(access.ServiceConfig{
		Store: s, Directory: s, Namespaces: s, Authorizer: authz, Reach: reach,
		Now: nil, NewID: nil, BootstrapAdmins: nil, Settings: reach.Settings, LimitGroups: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	return svc
}
