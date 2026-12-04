package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func revokeGrantRace(tb testing.TB, f *fixture, subject access.Subject, role string, obj identity.Object) func() {
	tb.Helper()

	return once(func() {
		fence, e := storetest.GrantWrite(tb, f.store, obj, time.Unix(2, 0), "grant:test")
		err := f.store.RevokeGrant(tb.Context(), grantID(subject, role, obj), fence, e, nil)
		if err != nil {
			tb.Fatalf("revoke grant: %v", err)
		}
	})
}

func TestGrantCoverCheckedInWriteTransactionDirect(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := context.Background()

	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	// Give acct the operator reach so cover passes at read time.
	f.grant(t, prn("acct"), access.RoleInstallationOperator, identity.ServerObject())

	svc, _ := racingService(t, f, revokeGrantRace(t, f, prn("acct"), access.RoleInstallationOperator, identity.ServerObject()))

	_, err := svc.Grant(ctx, testEntry(), acct, access.GrantInput{
		Object:  identity.PrincipalObject("prn-svc-ops"),
		Role:    access.RoleTokenManager,
		Subject: prn("bob"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant = %v, want ErrEscalation", err)
	}
}

func TestGrantCoverCheckedInWriteTransactionGroup(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := context.Background()

	acct := f.accountAdministrator(t, "acct")
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	f.grant(t, prn("acct"), access.RoleInstallationOperator, identity.ServerObject())
	group := f.group(t, "holders")

	svc, _ := racingService(t, f, revokeGrantRace(t, f, prn("acct"), access.RoleInstallationOperator, identity.ServerObject()))

	_, err := svc.Grant(ctx, testEntry(), acct, access.GrantInput{
		Object:  identity.PrincipalObject("prn-svc-ops"),
		Role:    access.RoleTokenManager,
		Subject: group,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant = %v, want ErrEscalation", err)
	}
}

type racingPrincipalStore struct {
	*sqlite.Store
	race func()
}

func (r *racingPrincipalStore) AddMember(ctx context.Context, m principal.Membership, e audit.Entry, more principal.MemberAudit) error {
	r.race()
	return r.Store.AddMember(ctx, m, e, more)
}

func TestMemberAddCoverCheckedInWriteTransaction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := context.Background()

	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	f.grant(t, prn("acct"), access.RoleInstallationOperator, identity.ServerObject())
	group := f.group(t, "operators")
	f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-svc-ops"))

	store := &racingPrincipalStore{Store: f.store, race: revokeGrantRace(t, f, prn("acct"), access.RoleInstallationOperator, identity.ServerObject())}
	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      store,
		Guard:      f.svc,
		GroupReach: f.svc,
		Namespaces: nil,
		Tokens:     f.svc,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	_, err = svc.AddMember(ctx, testEntry(), acct, group.ID, "prn-bob")
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("add member = %v, want ErrEscalation", err)
	}
}
