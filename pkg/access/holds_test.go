package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestHoldsGrantIn checks which grants apply to a namespace.
func TestHoldsGrantIn(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acme := identity.NamespaceObject("acme")

	for _, name := range []string{"direct", "narrow", "elsewhere", "everywhere", "none"} {
		f.person(t, name)
	}

	member := f.person(t, "member")
	group := f.group(t, "team", "member")

	f.grant(t, prn("direct"), access.RoleViewer, acme)
	f.grant(t, prn("narrow"), access.RoleViewer, f.unit(t, unitObject(t, "acme", "web/prod")))
	f.grant(t, prn("elsewhere"), access.RoleViewer, identity.NamespaceObject("beta"))
	f.grant(t, prn("everywhere"), access.RoleViewer, identity.ServerObject())
	f.grant(t, group, access.RoleViewer, acme)

	admin := principalNamed("root")
	admin.Admin = true

	reserved := principalNamed(identity.NamespaceServiceSubject("acme"))
	reserved.Admin = true

	cases := []struct {
		name string
		p    identity.Principal
		want bool
	}{
		{"a grant on the namespace", principalNamed("direct"), true},
		{"a grant on one unit of the namespace", principalNamed("narrow"), true},
		{"a grant through a group", member, true},
		{"a grant on the installation", principalNamed("everywhere"), true},
		{"an administrator", admin, true},
		{"a grant on another namespace", principalNamed("elsewhere"), false},
		{"no grant", principalNamed("none"), false},
		{"no record", principalNamed("ghost"), false},
		{"a reserved subject that claims to be an administrator", reserved, false},
		{"no subject", principalNamed(""), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := f.authz.HoldsGrantIn(t.Context(), tc.p, "acme")
			if err != nil || got != tc.want {
				t.Fatalf("HoldsGrantIn = %t, %v, want %t", got, err, tc.want)
			}
		})
	}
}

// principalNamed returns a person with the subject.
func principalNamed(subject string) identity.Principal {
	var p identity.Principal

	p.Subject, p.Kind = subject, identity.KindPerson

	return p
}

// TestHoldsGrantInWithNoReachOfTheInstallation checks that a grant on the
// installation does not count when the settings confine it to the installation.
func TestHoldsGrantInWithNoReachOfTheInstallation(t *testing.T) {
	t.Parallel()

	f := reachOff(t).fixture
	holder := f.person(t, "holder")

	f.grant(t, prn("holder"), access.RoleViewer, identity.ServerObject())

	if got, err := f.authz.HoldsGrantIn(t.Context(), holder, "acme"); err != nil || got {
		t.Fatalf("HoldsGrantIn = %t, %v, want false", got, err)
	}
}

// TestHoldsGrantInIgnoresAnExpiredGrant checks a grant before and after its end.
func TestHoldsGrantInIgnoresAnExpiredGrant(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	alice := f.person(t, "alice")
	storeExpiringGrantOn(t, f, expiringGrant{
		obj: identity.NamespaceObject("acme"), role: access.RoleWriter, subject: prn("alice"),
	})

	stored, err := f.store.GrantsOfSubjects(t.Context(), []access.Subject{prn("alice")})
	if err != nil || len(stored) != 1 || stored[0].ExpiresAt == nil {
		t.Fatalf("stored grants = %+v, %v, want one that expires", stored, err)
	}

	end := *stored[0].ExpiresAt

	for name, tc := range map[string]struct {
		now  time.Time
		want bool
	}{
		"before the end": {end.Add(-time.Minute), true},
		"after the end":  {end.Add(time.Minute), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			authz, err := access.NewAuthorizer(access.AuthorizerConfig{
				Now:   func() time.Time { return tc.now },
				Store: f.store, Callers: f.store, Collections: f.units, Units: f.store, Principals: f.store,
			})
			if err != nil {
				t.Fatalf("new authorizer: %v", err)
			}

			if got, err := authz.HoldsGrantIn(t.Context(), alice, "acme"); err != nil || got != tc.want {
				t.Fatalf("HoldsGrantIn = %t, %v, want %t", got, err, tc.want)
			}
		})
	}
}

// TestHoldsGrantInFailsClosed checks that a failed read gives the error and
// false.
func TestHoldsGrantInFailsClosed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	alice := f.person(t, "alice")

	cfg := access.AuthorizerConfig{
		Now:   nil,
		Store: f.store, Callers: failingCallers{}, Collections: f.units, Units: f.store, Principals: f.store,
	}

	authz, err := access.NewAuthorizer(cfg)
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	if got, err := authz.HoldsGrantIn(t.Context(), alice, "acme"); !errors.Is(err, errReadFailed) || got {
		t.Fatalf("HoldsGrantIn = %t, %v, want false and the read error", got, err)
	}
}

// grantStore answers the grants of a caller with fixed rows or an error.
type grantStore struct {
	access.Store

	err    error
	grants []access.Grant
}

func (s grantStore) GrantsOfSubjects(context.Context, []access.Subject) ([]access.Grant, error) {
	return s.grants, s.err
}

// TestHoldsGrantInChecksTheRows sends rows straight to the check that the store
// never returns: a grant of a principal of beta in acme does not count. It also
// checks that a failed read of the grants gives the error.
func TestHoldsGrantInChecksTheRows(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.namespaceBot(t, "prn-bot", "bot", "beta")
	bot := principalNamed(principal.NamespaceSubjectPrefix + "prn-bot")

	foreign := access.Grant{
		ExpiresAt: nil, CreatedAt: time.Time{}, Condition: nil, Object: identity.NamespaceObject("acme"),
		ID: "grt-foreign", Role: access.RoleViewer, CreatedBy: "root", Subject: prn("bot"),
	}

	for name, tc := range map[string]struct {
		store grantStore
		err   error
	}{
		"a grant outside the namespace of the holder": {
			grantStore{Store: f.store, err: nil, grants: []access.Grant{foreign}}, nil,
		},
		"a failed read": {grantStore{Store: f.store, err: errReadFailed, grants: nil}, errReadFailed},
	} {
		authz, err := access.NewAuthorizer(access.AuthorizerConfig{
			Now: nil, Store: tc.store, Callers: f.store, Collections: f.units, Units: f.store, Principals: f.store,
		})
		if err != nil {
			t.Fatalf("new authorizer: %v", err)
		}

		if got, err := authz.HoldsGrantIn(t.Context(), bot, "acme"); got || !errors.Is(err, tc.err) {
			t.Errorf("%s: HoldsGrantIn = %t, %v, want false, %v", name, got, err, tc.err)
		}
	}
}
