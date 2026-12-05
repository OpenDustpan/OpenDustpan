package access_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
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
		id := grantID(prn("svc-race"), access.RoleViewer, identity.ServerObject())
		if revokeErr := f2.store.RevokeGrant(t.Context(), id, fence, e, nil); revokeErr != nil {
			t.Errorf("racing revoke: %v", revokeErr)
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
