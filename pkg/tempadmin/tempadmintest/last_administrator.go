package tempadmintest

import (
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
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
			mustPrincipal(t, s, bobPrincipalID, "bob")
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
				mustRecord(t, s, bobPrincipalID, "bob", minuteLater)
				mustGroupMember(t, s, "grp-bob", bobPrincipalID)
				mustTimedGrant(t, s, "grt-bob", access.Subject{Kind: access.SubjectGroup, ID: "grp-bob"}, nil)
			},
		},
		{name: "carol is a site administrator by a group", want: nil, seed: func(t *testing.T, s Store) {
			t.Helper()
			mustPrincipal(t, s, carolPrincipalID, "carol")
			mustGroupMember(t, s, "grp-admins", carolPrincipalID)
			mustTimedGrant(t, s, "grt-admins", access.Subject{Kind: access.SubjectGroup, ID: "grp-admins"}, nil)
		}},
	}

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

	mustPrincipal(t, s, bobPrincipalID, "bob")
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
