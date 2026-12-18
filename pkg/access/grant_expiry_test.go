package access_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

func at(minute int) time.Time {
	return time.Date(2026, time.October, 13, 21, minute, 0, 0, time.UTC)
}

func TestAuthorizerDropsExpiredGrant(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	alice := f.person(t, "alice")
	storeExpiringGrant(t, f, access.RoleViewer, prn("alice"))
	now := at(5).Add(-time.Millisecond)
	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   func() time.Time { return now },
		Store: f.store, Callers: f.store, Collections: f.units, Units: f.store, Principals: f.store,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	obj := identity.NamespaceObject("acme")
	action := identity.ActionNamespaceRead
	if err := authz.Authorize(t.Context(), alice, action, obj); err != nil {
		t.Fatalf("before expiry: %v", err)
	}

	for _, instant := range []time.Time{at(5), at(10)} {
		now = instant
		err := authz.Authorize(t.Context(), alice, action, obj)
		denial, ok := errors.AsType[*identity.DeniedError](err)
		if !ok || denial.Subject != alice.Subject || denial.Action != action || denial.Object != obj {
			t.Fatalf("Authorize at %v: want a denial for the caller, action and namespace", now)
		}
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
		g, err := svc.Grant(t.Context(), testEntry(), granter, access.GrantInput{
			ExpiresAt: tc.at,
			Object:    identity.NamespaceObject("acme"),
			Role:      access.RoleViewer,
			Subject:   prn("bob"),
		})
		if !errors.Is(err, access.ErrInvalid) || g.ID != "" {
			t.Fatalf("%s: want ErrInvalid and no grant ID", tc.name)
		}
		grants, readErr := f.store.GrantsOf(t.Context(), prn("bob"))
		if readErr != nil || len(grants) != 0 {
			t.Fatalf("%s: grants = %d, want none, error = %v", tc.name, len(grants), readErr)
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
