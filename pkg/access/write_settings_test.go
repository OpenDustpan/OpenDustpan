package access_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Keep a good answer in the request cache for the checks before the write.
// The fresh read for the write must still refuse on a settings failure.
func failingWriteSettings(t *testing.T) (*fixture, identity.Principal, context.Context) {
	t.Helper()
	port := &switchSettings{inner: access.FixedSettings(true), fail: atomic.Bool{}}
	f := newFixtureWithSettings(t, nil, port)
	caller := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc", "svc")
	f.grant(t, prn("svc"), access.RoleViewer, identity.ServerObject())
	ctx := access.WithRequestCache(t.Context())
	if err := f.authz.Authorize(ctx, caller, identity.ActionServerManageAccess, identity.ServerObject()); err != nil {
		t.Fatal(err)
	}
	port.fail.Store(true)
	return f, caller, ctx
}

func TestGrantWriteSettings(t *testing.T) {
	t.Parallel()
	f, caller, ctx := failingWriteSettings(t)
	obj := identity.PrincipalObject("prn-svc")
	subject := prn("bob")
	_, err := f.svc.Grant(ctx, testEntry(), caller, access.GrantInput{
		ExpiresAt: nil, Object: obj, Role: access.RoleTokenManager, Subject: subject,
	})
	if !errors.Is(err, errSettingsDown) || errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant: %v, want the authorizer read error before the cover check", err)
	}
	assertNoGrants(t, f, subject, obj)
}

func TestRevokeAndConnectWriteSettings(t *testing.T) {
	t.Parallel()
	f, caller, ctx := failingWriteSettings(t)
	obj := identity.PrincipalObject("prn-svc")
	subject := prn("bob")
	f.grant(t, subject, access.RoleTokenManager, obj)
	id := grantID(subject, access.RoleTokenManager, obj)
	g, err := f.store.GetGrant(t.Context(), id)
	if err != nil {
		t.Fatalf("read seeded grant: %v", err)
	}
	check, err := f.svc.ConnectGrantCheck(ctx, caller, g)
	if check != nil || !errors.Is(err, errSettingsDown) {
		t.Error("connect must return no check and the settings error")
	}
	_, err = f.svc.Revoke(ctx, testEntry(), caller, obj, id)
	if !errors.Is(err, errSettingsDown) {
		t.Errorf("revoke: %v, want the settings error", err)
	}
	if _, err := f.store.GetGrant(t.Context(), id); err != nil {
		t.Fatalf("read grant after failed revoke: %v", err)
	}
}

func TestGroupWriteSettings(t *testing.T) {
	t.Parallel()
	f, caller, ctx := failingWriteSettings(t)
	group := f.group(t, "ops")
	f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-svc"))
	_, err := f.principals(t).AddMember(ctx, testEntry(), caller, group.ID, "prn-bob")
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errSettingsDown) {
		t.Fatalf("member add: %v, want denial with the settings error", err)
	}
	got, err := f.store.GetGroup(t.Context(), group.ID)
	if err != nil || got.MemberCount != 0 {
		t.Fatalf("group after refused add: %d members, %v", got.MemberCount, err)
	}
}
