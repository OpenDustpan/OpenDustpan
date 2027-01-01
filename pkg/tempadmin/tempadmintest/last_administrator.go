package tempadmintest

import (
	"context"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// carolPrincipalID is the principal ID of carol in the suite.
const carolPrincipalID = "prn-carol"

// lastCase is one installation in which alice is a temporary administrator
// with the role of a site administrator, from at(minuteBase) for one Lifetime.
type lastCase struct {
	seed func(t *testing.T, s Store)
	name string
	want []string
}

// testLastAdministrators proves which expiries leave no site administrator.
func testLastAdministrators(t *testing.T, s Store) {
	t.Helper()

	aliceEnd := at(minuteBase).Add(tempadmin.Lifetime)

	// Each step adds to the installation of the step before.
	steps := []lastCase{
		{name: "alice holds no grant", want: nil, seed: func(t *testing.T, s Store) {
			t.Helper()
			mustPrincipal(t, s, alicePrincipalID, "alice")
			mustRecord(t, s, alicePrincipalID, "alice", minuteBase)
		}},
		{name: "alice is the only one", want: []string{alicePrincipalID}, seed: func(t *testing.T, s Store) {
			t.Helper()
			mustGrant(t, s, "grt-alice", alicePrincipalID)
		}},
		{name: "bob has another role", want: []string{alicePrincipalID}, seed: func(t *testing.T, s Store) {
			t.Helper()
			mustPerson(t, s, bobPrincipalID, "bob")
			mustRoleGrant(t, s, "grt-bob-audit", bobPrincipalID, access.RoleAuditor)
		}},
		{
			name: "the grant of bob ends with the record of alice", want: []string{alicePrincipalID},
			seed: func(t *testing.T, s Store) {
				t.Helper()
				mustTimedGrant(t, s, "grt-bob-short", principalSubject(bobPrincipalID), &aliceEnd)
			},
		},
		{
			name: "bob is a temporary administrator that ends later",
			want: []string{bobPrincipalID},
			seed: func(t *testing.T, s Store) {
				t.Helper()
				mustRecord(t, s, bobPrincipalID, "corp:bob", minuteLater)
				mustGroupMember(t, s, "grp-bob", bobPrincipalID)
				mustTimedGrant(t, s, "grt-bob", access.Subject{Kind: access.SubjectGroup, ID: "grp-bob"}, nil)
			},
		},
		{name: "carol is a site administrator by a group", want: nil, seed: func(t *testing.T, s Store) {
			t.Helper()
			mustPerson(t, s, carolPrincipalID, "carol")
			mustGroupMember(t, s, "grp-admins", carolPrincipalID)
			mustTimedGrant(t, s, "grt-admins", access.Subject{Kind: access.SubjectGroup, ID: "grp-admins"}, nil)
		}},
	}

	mustProvider(t, s)

	for _, step := range steps {
		step.seed(t, s)
		checkLast(t, s, step.name, window{now: at(minuteBase), until: aliceEnd.Add(time.Hour)}, step.want)
	}
}

// testLastAdministratorWindow proves the bounds of the time window, and that a
// disabled person and an ended record do not count.
func testLastAdministratorWindow(t *testing.T, s Store) {
	t.Helper()

	end := at(minuteBase).Add(tempadmin.Lifetime)
	alice := []string{alicePrincipalID}

	mustProvider(t, s)
	mustPerson(t, s, bobPrincipalID, "bob")
	mustGrant(t, s, "grt-bob", bobPrincipalID)
	disableBySweep(t, s, bobPrincipalID)

	mustPrincipal(t, s, alicePrincipalID, "alice")
	mustRecord(t, s, alicePrincipalID, "alice", minuteBase)
	mustGrant(t, s, "grt-alice", alicePrincipalID)

	checkLast(t, s, "until is before the expiry", window{now: at(minuteBase), until: end.Add(-time.Millisecond)}, nil)
	checkLast(t, s, "until is the expiry", window{now: at(minuteBase), until: end}, alice)
	checkLast(t, s, "now is just before the expiry", window{now: end.Add(-time.Millisecond), until: end}, alice)
	checkLast(t, s, "now is the expiry", window{now: end, until: end.Add(time.Hour)}, nil)

	if err := s.ExpireTempAdmin(t.Context(), alicePrincipalID, entry(tempadmin.Ref(alicePrincipalID))); err != nil {
		t.Fatalf("expire temporary administrator: %v", err)
	}

	checkLast(t, s, "the record ended", window{now: at(minuteBase), until: end}, nil)
}

// window is a period of expiries.
type window struct{ now, until time.Time }

// checkLast fails unless the store lists the records of want in w, in order.
func checkLast(t *testing.T, s Store, name string, w window, want []string) {
	t.Helper()

	records, err := s.ListLastSiteAdministratorExpiries(t.Context(), w.now, w.until)
	if err != nil {
		t.Fatalf("%s: list: %v", name, err)
	}

	got := make([]string, 0, len(records))

	for i := range records {
		got = append(got, records[i].PrincipalID)

		stored, err := s.GetTempAdmin(t.Context(), records[i].PrincipalID)
		if err != nil || stored != records[i] {
			t.Errorf("%s: record = %+v, want the stored record %+v (%v)", name, records[i], stored, err)
		}
	}

	if !slices.Equal(got, want) {
		t.Fatalf("%s: principals = %v, want %v", name, got, want)
	}
}

// mustProvider stores the enabled identity provider of the persons of mustPerson.
func mustProvider(t *testing.T, s Store) {
	t.Helper()

	p := session.ProviderConfig{
		CreatedAt: at(0), UpdatedAt: at(0), ID: "corp", Mode: session.ModeOIDC, Issuer: "https://corp.idp.example",
		DisplayName: "Corp", ClientID: "dustpan", SealedSecret: []byte("sealed"), Scopes: []string{"profile"},
		OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		},
		CASServerURL: "", CASSubjectAttribute: "",
		HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "", HeaderKeyURL: "",
		HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil, Unreadable: nil,
		Version: 1, AutoCreate: true, Enabled: true, Directory: nil,
	}

	allowReach := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
	if err := s.CreateProviderConfig(t.Context(), p, entry("sign-in-provider:corp"), allowReach); err != nil {
		t.Fatalf("create the identity provider: %v", err)
	}
}

// mustPerson creates a person who can sign in with the provider of
// mustProvider.
func mustPerson(t *testing.T, s Store, id, name string) {
	t.Helper()
	mustPrincipal(t, s, id, "corp:"+name)
}

// principalSubject returns the subject of a grant of the principal id.
func principalSubject(id string) access.Subject {
	return access.Subject{Kind: access.SubjectPrincipal, ID: id}
}

// mustTimedGrant stores a site administrator grant of subject that ends at
// ends, or that has no end.
func mustTimedGrant(t *testing.T, s Store, id string, subject access.Subject, ends *time.Time) {
	t.Helper()

	g := access.Grant{
		ExpiresAt: ends, CreatedAt: at(minuteBase), Condition: nil, Object: identity.ServerObject(), ID: id,
		Role: access.RoleSiteAdministrator, CreatedBy: tempadmin.HostSubject, Subject: subject,
	}

	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}
	if err := s.CreateGrant(t.Context(), g, fence, entry(access.GrantRef(g)), nil); err != nil {
		t.Fatalf("grant %s: %v", id, err)
	}
}

// noAccessCase makes one more person or service that holds the role of a site
// administrator in a row, and no access by it.
type noAccessCase struct {
	seed func(t *testing.T, s Store)
	name string
}

// testLastAdministratorNoAccess proves that a row that gives no access does not
// hide the expiry of alice, the last site administrator.
func testLastAdministratorNoAccess(t *testing.T, s Store) {
	t.Helper()

	mustPrincipal(t, s, alicePrincipalID, "alice")
	mustRecord(t, s, alicePrincipalID, "alice", minuteBase)
	mustGrant(t, s, "grt-alice", alicePrincipalID)

	zero := namespace.Fence{Namespace: "", FailoverVersion: 0}
	period := window{now: at(minuteBase), until: at(minuteBase).Add(tempadmin.Lifetime)}

	for _, tc := range []noAccessCase{
		{name: "a service", seed: seedServiceAdministrator},
		{name: "a grant that somebody revoked", seed: func(t *testing.T, s Store) {
			t.Helper()
			mustPerson(t, s, "prn-revoked", "revoked")
			mustGrant(t, s, "grt-revoked", "prn-revoked")

			if err := s.RevokeGrant(t.Context(), "grt-revoked", zero, entry("grant:grt-revoked"), nil); err != nil {
				t.Fatalf("revoke: %v", err)
			}
		}},
		{name: "a deleted person", seed: func(t *testing.T, s Store) {
			t.Helper()
			mustPerson(t, s, "prn-deleted", "deleted")
			mustGrant(t, s, "grt-deleted", "prn-deleted")

			if err := s.DeletePrincipal(t.Context(), "prn-deleted", entry(principal.Ref("prn-deleted"))); err != nil {
				t.Fatalf("delete the person: %v", err)
			}
		}},
		{name: "a member that left the group", seed: func(t *testing.T, s Store) {
			t.Helper()
			mustAdminGroup(t, s, "left")

			err := s.RemoveMember(t.Context(), "grp-left", "prn-left", entry(principal.GroupRef("grp-left")))
			if err != nil {
				t.Fatalf("remove the member: %v", err)
			}
		}},
		{name: "a deleted group", seed: func(t *testing.T, s Store) {
			t.Helper()
			mustAdminGroup(t, s, "gone")

			if err := s.DeleteGroup(t.Context(), "grp-gone", entry(principal.GroupRef("grp-gone"))); err != nil {
				t.Fatalf("delete the group: %v", err)
			}
		}},
		{name: "a grant on a namespace", seed: seedNamespaceGrant},
		{name: "a person who cannot sign in", seed: func(t *testing.T, s Store) {
			t.Helper()
			mustPrincipal(t, s, "prn-nowhere", "nowhere:person")
			mustGrant(t, s, "grt-nowhere", "prn-nowhere")
		}},
	} {
		tc.seed(t, s)
		checkLast(t, s, tc.name, period, []string{alicePrincipalID})
	}

	// The provider comes last. With it, a removal in a case above is a removal of
	// the last site administrator who can sign in, which the store refuses.
	// Without it, no case proves that the row itself does not count.
	mustProvider(t, s)
	checkLast(t, s, "each row, with an identity provider", period, []string{alicePrincipalID})
}

// seedServiceAdministrator gives a service principal the role of a site
// administrator. A service principal cannot sign in to the console.
func seedServiceAdministrator(t *testing.T, s Store) {
	t.Helper()

	p := principal.Principal{
		BreakGlass: false, CreatedAt: at(0), UpdatedAt: at(0), DisabledAt: time.Time{}, ID: "prn-service",
		Subject: "corp:service", DisplayName: "Service", Kind: principal.KindService, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0,
	}
	if err := s.CreatePrincipal(t.Context(), p, entry(principal.Ref(p.ID))); err != nil {
		t.Fatalf("create the service: %v", err)
	}

	mustGrant(t, s, "grt-service", p.ID)
}

// seedNamespaceGrant gives a person the role of a site administrator on one
// namespace. The grant gives nothing on the installation.
func seedNamespaceGrant(t *testing.T, s Store) {
	t.Helper()
	mustPerson(t, s, "prn-narrow", "narrow")

	var ns namespace.Namespace

	ns.CreatedAt, ns.ID, ns.Name = at(0), namespace.NewID(), "acme"
	ns.PrimaryInstallation, ns.FailoverVersion = "local", 1

	g := access.Grant{
		ExpiresAt: nil, CreatedAt: at(0), Condition: nil, Object: identity.NamespaceObject(ns.Name), ID: "grt-narrow",
		Role: access.RoleSiteAdministrator, CreatedBy: tempadmin.HostSubject, Subject: principalSubject("prn-narrow"),
	}

	// The entry of @server names the namespace: the store builds the entry of
	// the grant.
	e := entry("namespace:acme")

	if err := s.CreateNamespaceWithGrants(t.Context(), ns, []access.Grant{g}, nil, e); err != nil {
		t.Fatalf("create the namespace with a grant: %v", err)
	}
}

// mustAdminGroup makes the person prn-<name> a member of the group grp-<name>,
// and gives the group the role of a site administrator.
func mustAdminGroup(t *testing.T, s Store, name string) {
	t.Helper()
	mustPerson(t, s, "prn-"+name, name)
	mustGroupMember(t, s, "grp-"+name, "prn-"+name)
	mustTimedGrant(t, s, "grt-"+name, access.Subject{Kind: access.SubjectGroup, ID: "grp-" + name}, nil)
}

// testLastAdministratorOwnGrant proves that the record of a person whose own
// grant ended is not listed.
func testLastAdministratorOwnGrant(t *testing.T, s Store) {
	t.Helper()

	end := at(minuteBase).Add(tempadmin.Lifetime)
	grantEnd := at(minuteLater)

	mustPrincipal(t, s, alicePrincipalID, "alice")
	mustRecord(t, s, alicePrincipalID, "alice", minuteBase)
	mustTimedGrant(t, s, "grt-alice", principalSubject(alicePrincipalID), &grantEnd)

	alice := []string{alicePrincipalID}
	checkLast(t, s, "the grant runs", window{now: grantEnd.Add(-time.Millisecond), until: end}, alice)
	checkLast(t, s, "the grant ended", window{now: grantEnd, until: end}, nil)
}
