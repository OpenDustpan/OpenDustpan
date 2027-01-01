package access_test

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// rebindAs creates the provider corp-ldap, with the check of caller in the
// write transaction of the store.
func rebindAs(t *testing.T, f *fixture, caller identity.Principal) error {
	t.Helper()

	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	return rebindWith(t, f.store, check)
}

func rebindWith(
	t *testing.T, st *sqlite.Store,
	check func(ctx context.Context, r principal.GroupReads, principals, groups []string) error,
) error {
	t.Helper()

	at := time.Unix(1, 0)
	p := session.ProviderConfig{
		CreatedAt: at, UpdatedAt: at, ID: "corp-ldap", Mode: session.ModeOIDC, Issuer: "https://idp.example",
		DisplayName: "Corp", ClientID: "dustpan", SealedSecret: []byte("sealed"), Scopes: nil,
		OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "", EmailClaim: "",
		},
		CASServerURL: "", CASSubjectAttribute: "", HeaderPreset: "", HeaderName: "",
		HeaderIssuer: "", HeaderAudience: "", HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "",
		HeaderTrustedProxies: nil, Unreadable: nil, Version: 1, AutoCreate: false, Enabled: true, Directory: nil,
	}

	return st.CreateProviderConfig(t.Context(), p, storetest.ServerChange(at, session.ProviderRef(p.ID)), check)
}

// directoryPerson stores the person zoe with a subject of corp-ldap.
func directoryPerson(t *testing.T, f *fixture) access.Subject {
	t.Helper()

	return directoryPersonNamed(t, f, "zoe")
}

// directoryPersonNamed stores an account that an administrator made before
// the provider existed. A person who already signed in through LDAP would
// trigger the lost-binding refusal before the store checks the caller's reach.
func directoryPersonNamed(t *testing.T, f *fixture, name string) access.Subject {
	t.Helper()

	at := time.Unix(0, 0)
	id := "prn-" + name

	err := f.store.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: "corp-ldap:" + name, DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
	}, storetest.ServerChange(at, principal.Ref(id)))
	if err != nil {
		t.Fatalf("create the person %q: %v", name, err)
	}

	return prn(name)
}

// TestProviderRebindRefusesALostDirectory verifies that even a caller with
// full reach cannot create an OpenID Connect provider over LDAP accounts
// whose directory record was lost.
func TestProviderRebindRefusesALostDirectory(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ldapDirectoryPerson(t, f)

	if err := rebindAs(t, f, admin()); !errors.Is(err, session.ErrProviderHasPeople) {
		t.Fatalf("create over a lost directory = %v, want ErrProviderHasPeople", err)
	}

	_, err := f.store.GetProviderConfig(t.Context(), "corp-ldap")
	if !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("provider after the refusal = %v, want ErrProviderNotFound", err)
	}
}

// TestProviderRebindNeedsTheReachOfThePeople proves that a caller creates a
// provider for an ID with people only with server:manage-sign-in and the whole
// reach of each person of the provider and of each of their groups.
func TestProviderRebindNeedsTheReachOfThePeople(t *testing.T) {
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
			f.grant(t, directoryPerson(t, f), access.RoleInstallationOperator, identity.ServerObject())

			return admin()
		}},
		{name: "a site administrator", allow: true, seed: func(t *testing.T, f *fixture) identity.Principal {
			t.Helper()
			f.grant(t, directoryPerson(t, f), access.RoleSiteAdministrator, identity.ServerObject())
			p := f.person(t, "root")
			f.grant(t, prn("root"), access.RoleSiteAdministrator, identity.ServerObject())

			return p
		}},
		{name: "people with no grant", allow: true, seed: func(t *testing.T, f *fixture) identity.Principal {
			t.Helper()
			directoryPerson(t, f)

			return manager(t, f)
		}},
		{name: "a person outside the reach", allow: false, seed: func(t *testing.T, f *fixture) identity.Principal {
			t.Helper()
			f.grant(t, directoryPerson(t, f), access.RoleInstallationOperator, identity.ServerObject())

			return manager(t, f)
		}},
		{
			name:  "a disabled person outside the reach",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				f.grant(t, directoryPerson(t, f), access.RoleInstallationOperator, identity.ServerObject())
				disablePerson(t, f, "prn-zoe")

				return manager(t, f)
			},
		},
		{
			name:  "a caller of the provider that holds the action through a group",
			allow: true,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()

				zoe := directoryPerson(t, f)
				f.grant(t, zoe, access.RoleViewer, identity.NamespaceObject("acme"))
				g := f.group(t, "managers", "zoe")
				role := f.customRole(t, identity.ActionServerManageSignIn)
				f.grant(t, g, role.ID, identity.ServerObject())
				f.grant(t, directoryPersonNamed(t, f, "yan"), role.ID, identity.ServerObject())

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
				f.grant(t, directoryPerson(t, f), access.RoleViewer, identity.NamespaceObject("acme"))

				return manager(t, f)
			},
		},
		{
			name:  "a group of a person outside the reach",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				directoryPerson(t, f)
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
				directoryPerson(t, f)

				return f.accountAdministrator(t, "acct")
			},
		},
		{
			name:  "a caller with no principal record",
			allow: false,
			seed: func(t *testing.T, f *fixture) identity.Principal {
				t.Helper()
				f.grant(t, directoryPerson(t, f), access.RoleViewer, identity.NamespaceObject("acme"))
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
			err := rebindAs(t, f, caller)

			if (err == nil) != tc.allow {
				t.Fatalf("err = %v, want allowed %t", err, tc.allow)
			}

			if err != nil && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("err = %v, want ErrDenied", err)
			}
		})
	}
}

// TestProviderRebindFollowsTheReachOfASiteAdministrator proves that a site
// administrator covers a person with a role in a namespace only while grants
// on the installation reach the namespaces.
func TestProviderRebindFollowsTheReachOfASiteAdministrator(t *testing.T) {
	t.Parallel()

	for _, reaches := range []bool{true, false} {
		t.Run(strconv.FormatBool(reaches), func(t *testing.T) {
			t.Parallel()

			f := newFixtureWithSettings(t, nil, access.FixedSettings(reaches))
			f.grant(t, directoryPerson(t, f), access.RoleViewer, identity.NamespaceObject("acme"))

			root := f.person(t, "root")
			f.grant(t, prn("root"), access.RoleSiteAdministrator, identity.ServerObject())

			err := rebindAs(t, f, root)
			if reaches && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}

			if !reaches && !errors.Is(err, access.ErrProviderReach) {
				t.Fatalf("err = %v, want ErrProviderReach", err)
			}
		})
	}
}

// TestProviderRebindChecksInTheWriteTransaction proves that a new grant and a
// revoke that commit after the start of the request count.
func TestProviderRebindChecksInTheWriteTransaction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	zoe := directoryPerson(t, f)
	caller, _ := f.signInManager(t)
	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	f.grant(t, zoe, access.RoleInstallationOperator, identity.ServerObject())

	if err := rebindWith(t, f.store, check); !errors.Is(err, access.ErrProviderReach) {
		t.Fatalf("err = %v, want ErrProviderReach", err)
	}
}

// TestProviderRebindCheckFailsClosed proves that the check refuses when the
// store gives reads that cannot answer the reach, and that it reads no setting
// in the transaction.
func TestProviderRebindCheckFailsClosed(t *testing.T) {
	t.Parallel()

	var inTx atomic.Bool

	f := newFixtureWithSettings(t, nil, beforeTxSettings{inTx: &inTx})
	caller, _ := f.signInManager(t)
	f.grant(t, prn("mia"), access.RoleViewer, identity.ServerObject())
	f.grant(t, directoryPerson(t, f), access.RoleViewer, identity.NamespaceObject("acme"))

	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	if err := check(t.Context(), nil, nil, nil); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", err)
	}

	inTx.Store(true)

	if err := rebindWith(t, f.store, check); err != nil {
		t.Fatalf("create with the setting from before the write: %v", err)
	}
}

// TestProviderRebindCountsARevoke proves that a caller who lost the action
// after the start of the request is refused.
func TestProviderRebindCountsARevoke(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	directoryPerson(t, f)
	caller, _ := f.signInManager(t)
	check := f.svc.ProviderRebindCheck(t.Context(), caller)

	disablePerson(t, f, "prn-mia")

	if err := rebindWith(t, f.store, check); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("err = %v, want ErrDenied", err)
	}
}

// disablePerson disables the principal id.
func disablePerson(t *testing.T, f *fixture, id string) {
	t.Helper()

	at := time.Unix(1, 0)
	if err := f.store.DisablePrincipal(t.Context(), id, storetest.ServerChange(at, principal.Ref(id))); err != nil {
		t.Fatalf("disable %q: %v", id, err)
	}
}
