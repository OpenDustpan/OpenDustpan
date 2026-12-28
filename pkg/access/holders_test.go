package access_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func principalSubject(name string) access.Subject {
	return access.Subject{Kind: access.SubjectPrincipal, ID: "prn-" + name}
}

// personsWith returns the sorted subjects that EachPersonWith gives.
func personsWith(t *testing.T, f *fixture, action identity.Action, obj identity.Object) []string {
	t.Helper()

	var got []string

	err := f.svc.EachPersonWith(t.Context(), action, obj, func(p principal.Principal) (bool, error) {
		got = append(got, p.Subject)

		return true, nil
	})
	if err != nil {
		t.Fatalf("EachPersonWith(%s, %s) = %v", action, obj, err)
	}

	slices.Sort(got)

	return got
}

// TestEachPersonWith proves that the walk gives each enabled person who holds
// the action through a grant or a group, once, and nobody else.
func TestEachPersonWith(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acme, beta, server := identity.NamespaceObject("acme"), identity.NamespaceObject("beta"), identity.ServerObject()

	for _, name := range []string{"site", "admin-a", "both", "viewer", "other", "off", "ended", "nobody"} {
		f.person(t, name)
	}

	f.installationService(t, "prn-bot", "bot")

	f.grant(t, principalSubject("site"), access.RoleSiteAdministrator, server)
	f.grant(t, principalSubject("admin-a"), access.RoleAdmin, acme)
	f.grant(t, principalSubject("both"), access.RoleAdmin, acme)
	f.grant(t, f.group(t, "admins", "both", "off", "site"), access.RoleAdmin, acme)
	f.grant(t, principalSubject("viewer"), access.RoleViewer, acme)
	f.grant(t, principalSubject("other"), access.RoleAdmin, beta)
	f.grant(t, principalSubject("bot"), access.RoleAdmin, acme)

	// The grant of this person ended long ago, so the Authorizer denies them.
	end := at(10).Add(24 * time.Hour)

	_, err := expiryTestService(t, f, at(10)).Grant(t.Context(), testEntry(), admin(), access.GrantInput{
		ExpiresAt: &end, Object: acme, Role: access.RoleAdmin, Subject: principalSubject("ended"),
	})
	if err != nil {
		t.Fatalf("grant with an end: %v", err)
	}

	change := storetest.ServerChange(time.Unix(1, 0), "principal:prn-off")
	if err = f.store.DisablePrincipal(t.Context(), "prn-off", change); err != nil {
		t.Fatalf("disable principal: %v", err)
	}

	for _, tc := range []struct {
		action identity.Action
		obj    identity.Object
		want   []string
	}{
		{identity.ActionInstallationManageGates, server, []string{"site"}},
		{identity.ActionNamespaceManageGates, acme, []string{"admin-a", "both", "site"}},
		{identity.ActionNamespaceManageGates, beta, []string{"other", "site"}},
	} {
		if got := personsWith(t, f, tc.action, tc.obj); !slices.Equal(got, tc.want) {
			t.Errorf("EachPersonWith(%s, %s) = %v, want %v", tc.action, tc.obj, got, tc.want)
		}
	}
}

// TestEachPersonWithReadsEveryPage proves that the walk reads more grants and
// more members than one page holds.
func TestEachPersonWithReadsEveryPage(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	members, want := make([]string, 0, principal.MaxLimit+1), make([]string, 0, 2*(principal.MaxLimit+1))

	for i := range principal.MaxLimit + 1 {
		member, holder := fmt.Sprintf("m-%04d", i), fmt.Sprintf("h-%04d", i)
		f.person(t, member)
		f.person(t, holder)
		f.grant(t, principalSubject(holder), access.RoleAdmin, identity.NamespaceObject("acme"))

		members, want = append(members, member), append(want, member, holder)
	}

	f.grant(t, f.group(t, "admins", members...), access.RoleAdmin, identity.NamespaceObject("acme"))
	slices.Sort(want)

	got := personsWith(t, f, identity.ActionNamespaceManageGates, identity.NamespaceObject("acme"))
	if !slices.Equal(got, want) {
		t.Fatalf("EachPersonWith gave %d persons, want %d", len(got), len(want))
	}
}

var errVisit = errors.New("visit failed")

// TestEachPersonWithStops proves that the walk stops when the visit says so,
// returns its error, and takes no object that is not the installation or a
// namespace.
func TestEachPersonWithStops(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	acme := identity.NamespaceObject("acme")

	for _, name := range []string{"a", "b"} {
		f.person(t, name)
		f.grant(t, principalSubject(name), access.RoleAdmin, acme)
	}

	for _, want := range []error{nil, errVisit} {
		calls := 0

		err := f.svc.EachPersonWith(
			t.Context(), identity.ActionNamespaceManageGates, acme, func(principal.Principal) (bool, error) {
				calls++

				return want != nil, want
			},
		)
		if !errors.Is(err, want) || calls != 1 {
			t.Fatalf("EachPersonWith() = %v after %d visits, want %v after one", err, calls, want)
		}
	}

	var none identity.Object

	for _, obj := range []identity.Object{
		none, identity.CollectionObject("acme", "prod"), identity.PrincipalObject("prn-a"),
	} {
		err := f.svc.EachPersonWith(
			t.Context(), identity.ActionNamespaceManageGates, obj,
			func(principal.Principal) (bool, error) { return true, nil },
		)
		if !errors.Is(err, access.ErrInvalid) {
			t.Fatalf("EachPersonWith(%q) = %v, want ErrInvalid", obj, err)
		}
	}
}
