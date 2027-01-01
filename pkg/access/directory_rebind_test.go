package access_test

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// ldapRebindAs binds the provider corp-ldap to another directory, with the check
// of caller in the write transaction of the store.
func ldapRebindAs(t *testing.T, f *fixture, caller identity.Principal) error {
	t.Helper()

	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	return ldapRebindWith(t, f.store, check)
}

func ldapRebindWith(t *testing.T, st *sqlite.Store, check dirrebind.Check) error {
	t.Helper()

	r, err := dirrebind.New("corp-ldap", "ldaps://new.example.org", "entryUUID", "moved", time.Unix(1, 0))
	if err != nil {
		t.Fatalf("new rebind: %v", err)
	}

	_, err = st.RebindDirectory(t.Context(), r, testEntry(), check)

	return err
}

// ldapDirectoryPerson stores the person zoe with a subject of corp-ldap.
func ldapDirectoryPerson(t *testing.T, f *fixture) access.Subject {
	t.Helper()

	return ldapDirectoryPersonNamed(t, f, "zoe")
}

// ldapDirectoryPersonNamed stores the person name with a subject of corp-ldap.
func ldapDirectoryPersonNamed(t *testing.T, f *fixture, name string) access.Subject {
	t.Helper()

	at := time.Unix(0, 0)
	id := "prn-" + name

	err := f.store.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: "corp-ldap:" + name, DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLDAP, Namespace: "", GroupCount: 0, BreakGlass: false,
	}, storetest.ServerChange(at, principal.Ref(id)))
	if err != nil {
		t.Fatalf("create the person %q: %v", name, err)
	}

	return prn(name)
}

// TestDirectoryProviderRebindNeedsTheReachOfThePeople proves that a caller binds a
// provider to another directory only with server:manage-sign-in and the whole
// reach of each person of the provider and of each of their groups.
func TestDirectoryProviderRebindNeedsTheReachOfThePeople(t *testing.T) {
	t.Parallel()

	manager := func(t *testing.T, f *fixture) identity.Principal {
		t.Helper()
		p, _ := f.signInManager(t)

		return p
	}

	tests := []struct {
		name  string
		seed  func(t *testing.T, f *fixture) identity.Principal
		allow bool
	}{
		{name: "the static administrator", allow: true, seed: func(t *testing.T, f *fixture) identity.Principal {
			t.Helper()
			f.grant(t, ldapDirectoryPerson(t, f), access.RoleInstallationOperator, identity.ServerObject())

			return admin()
		}},
		{name: "a site administrator", allow: true, seed: func(t *testing.T, f *fixture) identity.Principal {
			t.Helper()
			f.grant(t, ldapDirectoryPerson(t, f), access.RoleSiteAdministrator, identity.ServerObject())
			p := f.person(t, "root")
			f.grant(t, prn("root"), access.RoleSiteAdministrator, identity.ServerObject())

			return p
		}},
		{name: "people with no grant", allow: true, seed: func(t *testing.T, f *fixture) identity.Principal {
			t.Helper()
			ldapDirectoryPerson(t, f)

			return manager(t, f)
		}},
		{name: "a person outside the reach", allow: false, seed: func(t *testing.T, f *fixture) identity.Principal {
			t.Helper()
			f.grant(t, ldapDirectoryPerson(t, f), access.RoleInstallationOperator, identity.ServerObject())

			return manager(t, f)
		}},
		{
			name:  "a disabled person outside the reach",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				f.grant(t, ldapDirectoryPerson(t, f), access.RoleInstallationOperator, identity.ServerObject())
				ldapDisablePerson(t, f, "prn-zoe")

				return manager(t, f)
			},
		},
		{
			name:  "a caller of the provider that holds the action through a group",
			allow: true,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()

				zoe := ldapDirectoryPerson(t, f)
				f.grant(t, zoe, access.RoleViewer, identity.NamespaceObject("acme"))
				g := f.group(t, "managers", "zoe")
				role := f.customRole(t, identity.ActionServerManageSignIn)
				f.grant(t, g, role.ID, identity.ServerObject())
				f.grant(t, ldapDirectoryPersonNamed(t, f, "yan"), role.ID, identity.ServerObject())

				p := f.person(t, "mia")
				p.Subject = "corp-ldap:zoe"

				return p
			},
		},
		{
			name:  "a person with a role in one namespace",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				f.grant(t, ldapDirectoryPerson(t, f), access.RoleViewer, identity.NamespaceObject("acme"))

				return manager(t, f)
			},
		},
		{
			name:  "a group of a person outside the reach",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				ldapDirectoryPerson(t, f)
				g := f.group(t, "ops", "zoe")
				f.grant(t, g, access.RoleInstallationOperator, identity.ServerObject())

				return manager(t, f)
			},
		},
		{
			name:  "a caller that covers the people and lacks the action",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				ldapDirectoryPerson(t, f)

				return f.accountAdministrator(t, "acct")
			},
		},
		{
			name:  "a caller with no principal record",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				f.grant(t, ldapDirectoryPerson(t, f), access.RoleViewer, identity.NamespaceObject("acme"))
				p := manager(t, f)
				p.Subject = "ghost"

				return p
			},
		},
	}

	for i := range tests {
		tc := &tests[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			caller := tc.seed(t, f)
			err := ldapRebindAs(t, f, caller)

			if (err == nil) != tc.allow {
				t.Fatalf("err = %v, want allowed %t", err, tc.allow)
			}

			if err != nil && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("err = %v, want ErrDenied", err)
			}
		})
	}
}

// TestDirectoryProviderRebindChecksInTheWriteTransaction proves that a new grant and a
// revoke that commit after the start of the request count.
func TestDirectoryProviderRebindChecksInTheWriteTransaction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	zoe := ldapDirectoryPerson(t, f)
	caller, _ := f.signInManager(t)
	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	f.grant(t, zoe, access.RoleInstallationOperator, identity.ServerObject())

	if err := ldapRebindWith(t, f.store, check); !errors.Is(err, access.ErrProviderReach) {
		t.Fatalf("err = %v, want ErrProviderReach", err)
	}
}

// TestDirectoryProviderRebindCheckFailsClosed proves that the check refuses when the
// store gives reads that cannot answer the reach, and that it reads no setting
// in the transaction.
func TestDirectoryProviderRebindCheckFailsClosed(t *testing.T) {
	t.Parallel()

	var inTx atomic.Bool

	f := newFixtureWithSettings(t, nil, beforeTxSettings{inTx: &inTx})
	caller, _ := f.signInManager(t)
	f.grant(t, prn("mia"), access.RoleViewer, identity.ServerObject())
	f.grant(t, ldapDirectoryPerson(t, f), access.RoleViewer, identity.NamespaceObject("acme"))

	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	if err := check(t.Context(), nil, nil, nil); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", err)
	}

	inTx.Store(true)

	if err := ldapRebindWith(t, f.store, check); err != nil {
		t.Fatalf("rebind with the setting from before the write: %v", err)
	}
}

// TestDirectoryProviderRebindCountsARevoke proves that a caller who lost the action
// after the start of the request is refused.
func TestDirectoryProviderRebindCountsARevoke(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ldapDirectoryPerson(t, f)
	caller, _ := f.signInManager(t)
	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	ldapDisablePerson(t, f, "prn-mia")

	if err := ldapRebindWith(t, f.store, check); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", err)
	}
}

// ldapDisablePerson disables the principal id.
func ldapDisablePerson(t *testing.T, f *fixture, id string) {
	t.Helper()

	at := time.Unix(1, 0)
	if err := f.store.DisablePrincipal(t.Context(), id, storetest.ServerChange(at, principal.Ref(id))); err != nil {
		t.Fatalf("disable %q: %v", id, err)
	}
}
