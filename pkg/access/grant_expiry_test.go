package access_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func at(minute int) time.Time {
	return time.Date(2026, time.October, 13, 21, minute, 0, 0, time.UTC)
}

func TestAuthorizerDropsExpiredGrant(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	now := at(10)
	expiryPast := at(5)
	alice := f.person(t, "alice")

	g := access.Grant{
		CreatedAt: at(1),
		Condition: nil,
		ExpiresAt: &expiryPast,
		Object:    identity.NamespaceObject("acme"),
		ID:        "grt-expired",
		Role:      access.RoleViewer,
		CreatedBy: "admin",
		Subject:   prn("alice"),
	}
	fence, e := storetest.GrantWrite(t, f.store, identity.NamespaceObject("acme"), at(1), "grant:expired")
	if err := f.store.CreateGrant(t.Context(), g, fence, e, nil); err != nil {
		t.Fatalf("create grant: %v", err)
	}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   func() time.Time { return now },
		Store: f.store, Callers: f.store, Collections: f.units, Units: f.store, Principals: f.store,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	authorizeErr := authz.Authorize(t.Context(), alice, identity.ActionNamespaceRead, identity.NamespaceObject("acme"))
	if authorizeErr == nil {
		t.Fatal("expired grant allowed access, want denied")
	}

	// Exact expiry time also denies.
	exactNow := at(10)
	exactExpiry := exactNow
	g2 := access.Grant{
		CreatedAt: at(1),
		Condition: nil,
		ExpiresAt: &exactExpiry,
		Object:    identity.NamespaceObject("acme"),
		ID:        "grt-exact",
		Role:      access.RoleAuditor,
		CreatedBy: "admin",
		Subject:   prn("alice"),
	}
	fence2, e2 := storetest.GrantWrite(t, f.store, identity.NamespaceObject("acme"), at(1), "grant:exact")
	if createErr := f.store.CreateGrant(t.Context(), g2, fence2, e2, nil); createErr != nil {
		t.Fatalf("create exact grant: %v", createErr)
	}
	authzExact, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   func() time.Time { return exactNow },
		Store: f.store, Callers: f.store, Collections: f.units, Units: f.store, Principals: f.store,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}
	exactErr := authzExact.Authorize(t.Context(), alice, identity.ActionNamespaceRead, identity.NamespaceObject("acme"))
	if exactErr == nil {
		t.Fatal("grant at exact expiry allowed access, want denied")
	}
}

// expiryTestService returns a service over f that reads the clock from now.
func expiryTestService(t *testing.T, f *fixture, now time.Time) *access.Service {
	t.Helper()

	svc, err := access.NewService(access.ServiceConfig{
		Store: f.store, Directory: f.store, Namespaces: f.store, Authorizer: f.authz,
		Reach: access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store,
			Collections: f.units, Units: f.store, Settings: access.FixedSettings(true),
			Now: nil,
		},
		Now:   func() time.Time { return now },
		NewID: nil, BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	return svc
}

func TestGrantRefusesExpiryOutOfBounds(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	now := at(10)
	svc := expiryTestService(t, f, now)
	granter := admin()

	f.person(t, "bob")

	past := now.Add(-time.Second)
	atNow := now
	far := now.Add(367 * 24 * time.Hour)

	for _, tc := range []struct {
		name string
		at   *time.Time
	}{
		{name: "past", at: &past},
		{name: "now", at: &atNow},
		{name: "367 days", at: &far},
	} {
		_, err := svc.Grant(t.Context(), testEntry(), granter, access.GrantInput{
			ExpiresAt: tc.at,
			Object:    identity.NamespaceObject("acme"),
			Role:      access.RoleViewer,
			Subject:   prn("bob"),
		})
		if err == nil {
			t.Fatalf("%s: Grant error = nil, want error", tc.name)
		}
	}
}

func TestGrantKeepsExpiry(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	now := at(10)
	svc := expiryTestService(t, f, now)
	granter := admin()

	f.person(t, "carol")

	expiry := now.Add(24 * time.Hour)
	g, err := svc.Grant(t.Context(), testEntry(), granter, access.GrantInput{
		ExpiresAt: &expiry,
		Object:    identity.NamespaceObject("acme"),
		Role:      access.RoleViewer,
		Subject:   prn("carol"),
	})
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if g.ExpiresAt == nil || !g.ExpiresAt.Equal(expiry) {
		t.Fatalf("ExpiresAt = %v, want %v", g.ExpiresAt, expiry)
	}
	got, err := f.store.GetGrant(t.Context(), g.ID)
	if err != nil {
		t.Fatalf("GetGrant: %v", err)
	}
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(expiry) {
		t.Fatalf("stored ExpiresAt = %v, want %v", got.ExpiresAt, expiry)
	}
}
