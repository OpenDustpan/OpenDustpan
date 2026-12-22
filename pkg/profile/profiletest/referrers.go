package profiletest

import (
	"fmt"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// referrerCases are the cases of Revision.Reads and Store.Referrers.
func referrerCases() []struct {
	name string
	test func(t *testing.T, s Store)
} {
	return []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"a revision keeps its reads and referrers follow the newest revision", testReadsKept},
		{"referrers are ordered by name and hide deleted profiles", testReferrersOrder},
		{"referrers of an unknown namespace or profile are empty", testReferrersUnknown},
		{"a revision with reads that are not valid is refused and changes nothing", testReadsRefused},
		{"a stale fence writes no reads", testReadsFenced},
	}
}

// createReading creates the profile name whose first revision reads reads.
func createReading(
	t *testing.T, s Store, ns namespace.Namespace, name string, reads ...profile.ID,
) profile.Profile {
	t.Helper()

	p, r := newProfile(ns.Name, name)
	r.Reads = sortedIDs(reads)

	got, err := s.Profiles.Create(t.Context(), p, r, ns.Fence(), entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Create(%q) with reads %v: %v", name, reads, err)
	}

	return got
}

// saveReading saves the next revision of p, which reads reads.
func saveReading(
	t *testing.T, s Store, ns namespace.Namespace, p profile.Profile, reads ...profile.ID,
) profile.Profile {
	t.Helper()

	r := nextRevision(p, doc)
	r.Reads = sortedIDs(reads)

	got, err := s.Profiles.Save(t.Context(), anchor(ns.Name, p.ID, p.Latest), r, ns.Fence(),
		entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Save of %s with reads %v: %v", p.Name, reads, err)
	}

	return got
}

func sortedIDs(ids []profile.ID) []profile.ID {
	out := slices.Clone(ids)
	slices.Sort(out)

	return out
}

// wantReferrers checks that the referrers of id are want, by name and
// revision, in order.
func wantReferrers(t *testing.T, s Store, ns namespace.Name, id profile.ID, want ...profile.Referrer) {
	t.Helper()

	got, err := s.Profiles.Referrers(t.Context(), ns, id)
	if err != nil {
		t.Fatalf("Referrers(%s): %v", id, err)
	}

	if !slices.Equal(got, want) {
		t.Errorf("Referrers(%s) = %+v, want %+v", id, got, want)
	}
}

// wantReads checks the reads of revision number of p.
func wantReads(t *testing.T, s Store, p profile.Profile, number int, want ...profile.ID) {
	t.Helper()

	r, err := s.Profiles.Revision(t.Context(), p.Namespace, p.ID, profile.At{Number: number, Tag: ""})
	if err != nil {
		t.Fatalf("Revision %d of %s: %v", number, p.Name, err)
	}

	if !slices.Equal(r.Reads, sortedIDs(want)) {
		t.Errorf("Reads of revision %d of %s = %v, want %v", number, p.Name, r.Reads, sortedIDs(want))
	}
}

func testReadsKept(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	a := create(t, s, ns, "shared/tags")
	b := create(t, s, ns, "network/prod")
	c := createReading(t, s, ns, "payments/aws-prod", a.ID, b.ID)

	wantReads(t, s, c, 1, a.ID, b.ID)
	wantReferrers(t, s, ns.Name, a.ID, profile.Referrer{ID: c.ID, Name: c.Name, Revision: 1})
	wantReferrers(t, s, ns.Name, b.ID, profile.Referrer{ID: c.ID, Name: c.Name, Revision: 1})
	wantReferrers(t, s, ns.Name, c.ID)

	c = saveReading(t, s, ns, c, b.ID)

	wantReads(t, s, c, 1, a.ID, b.ID)
	wantReads(t, s, c, secondRevision, b.ID)
	wantReferrers(t, s, ns.Name, a.ID)
	wantReferrers(t, s, ns.Name, b.ID, profile.Referrer{ID: c.ID, Name: c.Name, Revision: secondRevision})

	revs, err := s.Profiles.Revisions(t.Context(), ns.Name, c.ID, 0, bigPage)
	if err != nil || len(revs) != secondRevision {
		t.Fatalf("Revisions = %d, %v", len(revs), err)
	}

	both := sortedIDs([]profile.ID{a.ID, b.ID})
	if !slices.Equal(revs[0].Reads, []profile.ID{b.ID}) || !slices.Equal(revs[1].Reads, both) {
		t.Errorf("Revisions reads = %v, %v", revs[0].Reads, revs[1].Reads)
	}

	c = saveReading(t, s, ns, c)

	wantReads(t, s, c, c.Latest)
	wantReferrers(t, s, ns.Name, b.ID)
}

func testReferrersOrder(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	shared := create(t, s, ns, "shared/tags")
	zeta := createReading(t, s, ns, "zeta", shared.ID)
	alpha := createReading(t, s, ns, "alpha", shared.ID)
	mid := createReading(t, s, ns, "mid/one", shared.ID)

	wantReferrers(t, s, ns.Name, shared.ID,
		profile.Referrer{ID: alpha.ID, Name: alpha.Name, Revision: 1},
		profile.Referrer{ID: mid.ID, Name: mid.Name, Revision: 1},
		profile.Referrer{ID: zeta.ID, Name: zeta.Name, Revision: 1},
	)

	remove(t, s, ns, mid)

	wantReferrers(t, s, ns.Name, shared.ID,
		profile.Referrer{ID: alpha.ID, Name: alpha.Name, Revision: 1},
		profile.Referrer{ID: zeta.ID, Name: zeta.Name, Revision: 1},
	)
}

func testReferrersUnknown(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	other := newNamespace(t, s, "other")
	shared := create(t, s, ns, "shared/tags")
	createReading(t, s, ns, "reader", shared.ID)

	wantReferrers(t, s, "nowhere", shared.ID)
	wantReferrers(t, s, other.Name, shared.ID)
	wantReferrers(t, s, ns.Name, profile.NewID())
}

// testReadsRefused proves that the store refuses each list of reads that the
// service never makes, as a defense-in-depth layer: the service resolves the
// reads from the names of the document, and the store does not rely on it.
func testReadsRefused(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	other := newNamespace(t, s, "other")
	shared := create(t, s, ns, "shared/tags")
	foreign := create(t, s, other, "shared/tags")
	gone := create(t, s, ns, "gone")
	remove(t, s, ns, gone)

	host := create(t, s, ns, "host")

	tests := []struct {
		name  string
		reads []profile.ID
		self  bool
	}{
		{"an ID that is not valid", []profile.ID{"not-an-id"}, false},
		{"an empty ID", []profile.ID{""}, false},
		{"the same ID twice", []profile.ID{shared.ID, shared.ID}, false},
		{"IDs out of order", descending(shared.ID, host.ID), false},
		{"the profile itself", nil, true},
		{"a profile of another namespace", []profile.ID{foreign.ID}, false},
		{"a deleted profile", []profile.ID{gone.ID}, false},
		{"an unknown profile", []profile.ID{profile.NewID()}, false},
	}

	for i, tc := range tests {
		t.Run("create "+tc.name, func(t *testing.T) {
			p, r := newProfile(ns.Name, fmt.Sprintf("new-%d", i))
			r.Reads = tc.reads

			if tc.self {
				r.Reads = []profile.ID{p.ID}
			}

			_, err := s.Profiles.Create(t.Context(), p, r, ns.Fence(), entries(ns.Name, "profile:write"))
			wantErr(t, "Create", err, profile.ErrInvalid)

			if _, getErr := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(p.ID)); getErr == nil {
				t.Error("a refused Create stored the profile")
			}
		})

		t.Run("save "+tc.name, func(t *testing.T) {
			r := nextRevision(host, doc)
			r.Reads = tc.reads

			if tc.self {
				r.Reads = []profile.ID{host.ID}
			}

			_, err := s.Profiles.Save(t.Context(), anchor(ns.Name, host.ID, host.Latest), r, ns.Fence(),
				entries(ns.Name, "profile:write"))
			wantErr(t, "Save", err, profile.ErrInvalid)
		})
	}

	got, err := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(host.ID))
	if err != nil || got.Latest != 1 {
		t.Errorf("a refused Save moved the newest revision: %+v, %v", got, err)
	}

	wantReferrers(t, s, ns.Name, shared.ID)
	wantReferrers(t, s, ns.Name, host.ID)
	wantReferrers(t, s, other.Name, foreign.ID)
}

// descending returns a and b with the larger ID first.
func descending(a, b profile.ID) []profile.ID {
	if a < b {
		return []profile.ID{b, a}
	}

	return []profile.ID{a, b}
}

func testReadsFenced(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	shared := create(t, s, ns, "shared/tags")
	host := create(t, s, ns, "host")

	stale := ns.Fence()
	stale.FailoverVersion = ns.FailoverVersion - 1

	r := nextRevision(host, doc)
	r.Reads = []profile.ID{shared.ID}

	_, err := s.Profiles.Save(t.Context(), anchor(ns.Name, host.ID, host.Latest), r, stale,
		entries(ns.Name, "profile:write"))
	wantErr(t, "Save with a stale fence", err, namespace.ErrFenced)

	p, pr := newProfile(ns.Name, "reader")
	pr.Reads = []profile.ID{shared.ID}

	_, err = s.Profiles.Create(t.Context(), p, pr, stale, entries(ns.Name, "profile:write"))
	wantErr(t, "Create with a stale fence", err, namespace.ErrFenced)

	wantReferrers(t, s, ns.Name, shared.ID)
}
