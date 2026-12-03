package access_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

func TestCoverDirectTokenGrantCoveringAndNonCovering(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	bob := f.person(t, "bob")
	f.person(t, "carol")
	f.installationService(t, "prn-svc", "svc")
	server := identity.ServerObject()
	f.grant(t, prn("svc"), access.RoleInstallationOperator, server)
	// bob can manage access but does not cover svc reach yet.
	f.grant(t, prn("bob"), access.RoleAccountAdministrator, server)

	_, err := f.svc.Grant(ctx, testEntry(), bob, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc"), Role: access.RoleTokenManager, Subject: prn("carol"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering token grant err = %v, want ErrEscalation", err)
	}
	assertNoGrants(t, f, prn("carol"), identity.PrincipalObject("prn-svc"))

	f.grant(t, prn("bob"), access.RoleSiteAdministrator, server)
	_, err = f.svc.Grant(ctx, testEntry(), bob, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc"), Role: access.RoleTokenManager, Subject: prn("carol"),
	})
	if err != nil {
		t.Fatalf("covering token grant: %v", err)
	}
}

func TestCoverGroupTokenGrantCoveringAndNonCovering(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	bob := f.person(t, "bob")
	f.person(t, "carol")
	ops := f.group(t, "ops")
	f.installationService(t, "prn-svc", "svc")
	server := identity.ServerObject()
	svcObj := identity.PrincipalObject("prn-svc")
	f.grant(t, prn("svc"), access.RoleInstallationOperator, server)
	f.grant(t, prn("bob"), access.RoleAccountAdministrator, server)

	_, err := f.svc.Grant(ctx, testEntry(), bob, access.GrantInput{
		Object: svcObj, Role: access.RoleTokenManager, Subject: ops,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering group token grant err = %v, want ErrEscalation", err)
	}
	assertNoGrants(t, f, ops, svcObj)

	f.grant(t, prn("bob"), access.RoleSiteAdministrator, server)
	_, err = f.svc.Grant(ctx, testEntry(), bob, access.GrantInput{
		Object: svcObj, Role: access.RoleTokenManager, Subject: ops,
	})
	if err != nil {
		t.Fatalf("covering group token grant: %v", err)
	}
}

func TestCoverDirectTokenGrantRefusedAfterRacingRevoke(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	bob := f.person(t, "bob")
	f.person(t, "carol")
	f.installationService(t, "prn-svc", "svc")
	server := identity.ServerObject()
	svcObj := identity.PrincipalObject("prn-svc")
	f.grant(t, prn("svc"), access.RoleViewer, server)
	f.grant(t, prn("bob"), access.RoleViewer, server)

	svc, _ := racingService(t, f, revokeRace(t, f, prn("bob"), access.RoleViewer, server))

	_, err := svc.Grant(ctx, testEntry(), bob, access.GrantInput{
		Object: svcObj, Role: access.RoleTokenManager, Subject: prn("carol"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("token grant after racing revoke: err = %v, want ErrEscalation", err)
	}
	assertNoGrants(t, f, prn("carol"), svcObj)
}

func TestCoverGroupTokenGrantRefusedAfterRacingRevoke(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	bob := f.person(t, "bob")
	ops := f.group(t, "ops")
	f.installationService(t, "prn-svc", "svc")
	server := identity.ServerObject()
	svcObj := identity.PrincipalObject("prn-svc")
	f.grant(t, prn("svc"), access.RoleViewer, server)
	f.grant(t, prn("bob"), access.RoleViewer, server)

	svc, _ := racingService(t, f, revokeRace(t, f, prn("bob"), access.RoleViewer, server))

	_, err := svc.Grant(ctx, testEntry(), bob, access.GrantInput{
		Object: svcObj, Role: access.RoleTokenManager, Subject: ops,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("group token grant after racing revoke: err = %v, want ErrEscalation", err)
	}
	assertNoGrants(t, f, ops, svcObj)
}

func TestCoverMemberAddCoveringAndNonCovering(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	bob := f.person(t, "bob")
	f.person(t, "carol")
	ops := f.group(t, "ops")
	f.installationService(t, "prn-svc", "svc")
	server := identity.ServerObject()
	f.grant(t, prn("svc"), access.RoleInstallationOperator, server)
	f.grant(t, ops, access.RoleTokenManager, identity.PrincipalObject("prn-svc"))
	// bob has no cover on svc reach (svc is operator).
	f.grant(t, prn("bob"), access.RoleAccountAdministrator, server)

	principalsSvc := f.principals(t)
	_, err := principalsSvc.AddMember(ctx, testEntry(), bob, ops.ID, "prn-carol")
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering add member err = %v, want ErrEscalation", err)
	}

	f.grant(t, prn("bob"), access.RoleSiteAdministrator, server)
	if _, err := principalsSvc.AddMember(ctx, testEntry(), bob, ops.ID, "prn-carol"); err != nil {
		t.Fatalf("covering add member: %v", err)
	}
}

func TestCoverMemberAddRefusedAfterRacingRevoke(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	bob := f.person(t, "bob")
	f.person(t, "carol")
	ops := f.group(t, "ops")
	f.installationService(t, "prn-svc", "svc")
	server := identity.ServerObject()
	svcObj := identity.PrincipalObject("prn-svc")
	f.grant(t, prn("svc"), access.RoleViewer, server)
	f.grant(t, ops, access.RoleTokenManager, svcObj)
	f.grant(t, prn("bob"), access.RoleViewer, server)

	svc, _ := racingService(t, f, revokeRace(t, f, prn("bob"), access.RoleViewer, server))
	ps, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: f.store, Guard: svc, GroupReach: svc,
		Namespaces: nil, Tokens: svc, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	_, err = ps.AddMember(ctx, testEntry(), bob, ops.ID, "prn-carol")
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("add member after racing revoke: err = %v, want ErrEscalation", err)
	}

	members, _, err := f.store.ListMembers(ctx, ops.ID, principal.Query{
		After: "", Low: "", High: "", Limit: 10, InstallationOnly: false,
	})
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	for _, m := range members {
		if m.Principal.ID == "prn-carol" {
			t.Fatalf("member added after racing revoke: %+v", m)
		}
	}
}

// serializationStore refuses every grant write with ErrSerialization, as a
// PostgreSQL serializable transaction does when another write wins.
type serializationStore struct {
	*sqlite.Store

	attempts int
}

// CreateGrant implements access.Store.
func (s *serializationStore) CreateGrant(
	context.Context, access.Grant, namespace.Fence, audit.Entry, access.GrantCheck,
) error {
	s.attempts++

	return access.ErrSerialization
}

// TestCoverGrantRetriesThreeTimes proves that a grant write that loses three
// serialization races answers ErrSerialization, and that the service makes
// exactly three attempts.
func TestCoverGrantRetriesThreeTimes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	bob := f.person(t, "bob")
	f.person(t, "carol")
	f.installationService(t, "prn-svc", "svc")
	server := identity.ServerObject()
	f.grant(t, prn("svc"), access.RoleViewer, server)
	f.grant(t, prn("bob"), access.RoleAccountAdministrator, server)

	store := &serializationStore{Store: f.store, attempts: 0}
	svc := f.serviceOverStore(t, store, f.reach())

	_, err := svc.Grant(ctx, testEntry(), bob, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc"), Role: access.RoleTokenManager, Subject: prn("carol"),
	})
	if !errors.Is(err, access.ErrSerialization) {
		t.Fatalf("grant after three races: err = %v, want ErrSerialization", err)
	}

	if store.attempts != 3 {
		t.Fatalf("attempts = %d, want 3", store.attempts)
	}
}
