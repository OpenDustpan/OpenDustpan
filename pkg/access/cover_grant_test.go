package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestGrantCoverCheckedInWriteTransactionDirect(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.installationService(t, "prn-svc-plain", "svc-plain")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	f.grant(t, prn("svc-plain"), access.RoleViewer, identity.ServerObject())

	ops := identity.PrincipalObject("prn-svc-ops")
	plain := identity.PrincipalObject("prn-svc-plain")

	_, err := f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: plain, Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if err != nil {
		t.Fatalf("covering direct grant: %v", err)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: ops, Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering direct grant: err = %v, want ErrEscalation", err)
	}

	f2 := newFixture(t)
	acct2 := f2.accountAdministrator(t, "acct")
	f2.person(t, "bob")
	f2.installationService(t, "prn-svc-race", "svc-race")
	f2.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())
	svc, _ := racingService(t, f2, once(func() {
		fence, e := storetest.GrantWrite(t, f2.store, identity.ServerObject(), time.Unix(1, 0), "grant:raced")
		if err := f2.store.RevokeGrant(t.Context(), grantID(prn("svc-race"), access.RoleViewer, identity.ServerObject()), fence, e, nil); err != nil {
			t.Errorf("racing revoke: %v", err)
		}
		f2.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	}))

	_, err = svc.Grant(t.Context(), testEntry(), acct2, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-race"), Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("direct grant after racing reach change: err = %v, want ErrEscalation", err)
	}
	assertNoGrants(t, f2, prn("bob"), identity.PrincipalObject("prn-svc-race"))
}

func TestGrantCoverCheckedInWriteTransactionGroup(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	group := f.group(t, "holders")
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.installationService(t, "prn-svc-plain", "svc-plain")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	f.grant(t, prn("svc-plain"), access.RoleViewer, identity.ServerObject())

	_, err := f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-plain"), Role: access.RoleTokenManager, Subject: group,
	})
	if err != nil {
		t.Fatalf("covering group grant: %v", err)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-ops"), Role: access.RoleTokenManager, Subject: group,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering group grant: err = %v, want ErrEscalation", err)
	}

	f2 := newFixture(t)
	acct2 := f2.accountAdministrator(t, "acct")
	group2 := f2.group(t, "holders")
	f2.installationService(t, "prn-svc-race", "svc-race")
	f2.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())
	svc, _ := racingService(t, f2, once(func() {
		f2.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	}))

	_, err = svc.Grant(t.Context(), testEntry(), acct2, access.GrantInput{
		Object: identity.PrincipalObject("prn-svc-race"), Role: access.RoleTokenManager, Subject: group2,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("group grant after racing reach change: err = %v, want ErrEscalation", err)
	}
	assertNoGrants(t, f2, group2, identity.PrincipalObject("prn-svc-race"))
}

type racingMemberStore struct {
	principal.Store
	race func()
}

func (r racingMemberStore) AddMember(ctx context.Context, m principal.Membership, e audit.Entry, check principal.MemberCheck, more principal.MemberAudit) error {
	r.race()
	return r.Store.AddMember(ctx, m, e, check, more)
}

func TestMemberAddCoverCheckedInWriteTransaction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	ps := f.principals(t)
	group := f.group(t, "holders")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-plain", "svc-plain")
	f.grant(t, prn("svc-plain"), access.RoleViewer, identity.ServerObject())
	f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-svc-plain"))

	_, err := ps.AddMember(t.Context(), testEntry(), acct, group.ID, "prn-bob")
	if err != nil {
		t.Fatalf("covering member add: %v", err)
	}

	f2 := newFixture(t)
	acct2 := f2.accountAdministrator(t, "acct")
	ps2 := f2.principals(t)
	group2 := f2.group(t, "holders")
	f2.person(t, "bob")
	f2.installationService(t, "prn-svc-race", "svc-race")
	f2.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())
	f2.grant(t, group2, access.RoleTokenManager, identity.PrincipalObject("prn-svc-race"))

	// non-covering case: target got stronger grant before add attempt.
	f2.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	_, err = ps2.AddMember(t.Context(), testEntry(), acct2, group2.ID, "prn-bob")
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("non-covering member add: err = %v, want ErrDenied", err)
	}

	f3 := newFixture(t)
	acct3 := f3.accountAdministrator(t, "acct")
	group3 := f3.group(t, "holders")
	f3.person(t, "bob")
	f3.installationService(t, "prn-svc-race2", "svc-race2")
	f3.grant(t, prn("svc-race2"), access.RoleViewer, identity.ServerObject())
	f3.grant(t, group3, access.RoleTokenManager, identity.PrincipalObject("prn-svc-race2"))

	raced := racingMemberStore{Store: f3.store, race: once(func() {
		f3.grant(t, prn("svc-race2"), access.RoleInstallationOperator, identity.ServerObject())
	})}
	ps3, err := principal.NewService(principal.Config{
		Store: raced, Guard: f3.svc, GroupReach: f3.svc, Namespaces: nil, Tokens: f3.svc,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}
	_, err = ps3.AddMember(t.Context(), testEntry(), acct3, group3.ID, "prn-bob")
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("member add after racing reach change: err = %v, want ErrDenied", err)
	}
	members, _, err := f3.store.ListMembers(t.Context(), group3.ID, principal.Query{Limit: 10})
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	for _, m := range members {
		if m.PrincipalID == "prn-bob" {
			t.Fatalf("member add committed despite racing reach change: %+v", m)
		}
	}
}
