package profiletest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// retractCases are the cases of Store.Retract.
func retractCases() []struct {
	name string
	test func(t *testing.T, s Store)
} {
	return []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"retract marks the revision and moves its tags", testRetractMovesTags},
		{"retract of the newest revision fails", testRetractNewest},
		{"retract on a stale read is a conflict and changes nothing", testRetractStale},
		{"retract that is not valid is refused and changes nothing", testRetractInvalid},
		{"a tag never moves to a retracted revision", testRetractTagRefused},
		{"a stale fence or a bad audit entry refuses a retract", testRetractFenced},
	}
}

// retractOf is a retract of revision number of p with its tags tags.
func retractOf(ns namespace.Name, p profile.Profile, number, replacement int, tags ...profile.TagName) profile.Retract {
	return profile.Retract{
		Namespace: ns, Profile: p.ID, Number: number, Latest: p.Latest, Tags: tags,
		Record: profile.Retraction{
			Replacement: replacement, Reason: "a secret in a plain value", By: subject,
			At: epoch().Add(time.Hour),
		},
	}
}

func retract(t *testing.T, s Store, ns namespace.Namespace, r profile.Retract) {
	t.Helper()

	if err := s.Profiles.Retract(t.Context(), r, ns.Fence(), entries(ns.Name, "profile:manage")); err != nil {
		t.Fatalf("Retract(%d): %v", r.Number, err)
	}
}

func testRetractMovesTags(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)
	setTag(t, s, ns, tagMove(ns.Name, p, "stable", 0, 1))
	setTag(t, s, ns, tagMove(ns.Name, p, "canary", 0, 1))
	setTag(t, s, ns, tagMove(ns.Name, p, "other", 0, 2))

	retract(t, s, ns, retractOf(ns.Name, p, 1, 2, "canary", "stable"))
	wantTags(t, s, ns.Name, p, "canary=2", "other=2", "stable=2")

	checkRetracted(t, s, ns.Name, p)
}

// checkRetracted checks that revision 1 of p is retracted for revision 2 with
// its record and its document, that only revision 1 is retracted, and that
// revision 3 is still the newest.
func checkRetracted(t *testing.T, s Store, ns namespace.Name, p profile.Profile) {
	t.Helper()

	r, err := s.Profiles.Revision(t.Context(), ns, p.ID, profile.At{Number: 1, Tag: ""})
	if err != nil || r.Retracted == nil {
		t.Fatalf("revision 1 = %+v, %v, want it retracted", r, err)
	}

	want := profile.Retraction{
		Replacement: 2, Reason: "a secret in a plain value", By: subject, At: epoch().Add(time.Hour),
	}
	if got := *r.Retracted; got.Replacement != want.Replacement || got.By != want.By || got.Reason != want.Reason ||
		!got.At.Equal(want.At) {
		t.Errorf("record of revision 1 = %+v, want %+v", got, want)
	}

	if string(r.Document) != doc {
		t.Errorf("document of the retracted revision = %q, want it kept byte for byte", r.Document)
	}

	checkOnlyFirstRetracted(t, s, ns, p)
}

// checkOnlyFirstRetracted checks that only revision 1 of p is retracted, and
// that revision 3 is still the newest.
func checkOnlyFirstRetracted(t *testing.T, s Store, ns namespace.Name, p profile.Profile) {
	t.Helper()

	revs, err := s.Profiles.Revisions(t.Context(), ns, p.ID, 0, bigPage)
	if err != nil || len(revs) != 3 || revs[2].Retracted == nil || revs[0].Retracted != nil {
		t.Errorf("revisions = %+v, %v, want only revision 1 retracted", revs, err)
	}

	got, err := s.Profiles.Get(t.Context(), ns, profile.RefByID(p.ID))
	if err != nil || got.Latest != 3 {
		t.Errorf("profile after the retract = %+v, %v, want revision 3 the newest", got, err)
	}
}

func testRetractNewest(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)

	err := s.Profiles.Retract(t.Context(), retractOf(ns.Name, p, 3, 2), ns.Fence(),
		entries(ns.Name, "profile:manage"))
	wantErr(t, "Retract of the newest revision", err, profile.ErrInvalid)

	// A Latest that the caller sets above the newest revision does not
	// make the newest revision retractable.
	high := retractOf(ns.Name, p, 3, 2)
	high.Latest = 4

	err = s.Profiles.Retract(t.Context(), high, ns.Fence(), entries(ns.Name, "profile:manage"))
	wantErr(t, "Retract of the newest revision with a stale latest", err, profile.ErrConflict)

	r, err := s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 3, Tag: ""})
	if err != nil || r.Retracted != nil {
		t.Errorf("revision 3 = %+v, %v, want it not retracted", r.Retracted, err)
	}
}

func testRetractStale(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)
	setTag(t, s, ns, tagMove(ns.Name, p, "stable", 0, 1))

	old := p
	old.Latest = 2

	cases := []struct {
		name    string
		retract profile.Retract
	}{
		{"a stale newest revision", retractOf(ns.Name, old, 1, 2, "stable")},
		{"a tag that the caller did not read", retractOf(ns.Name, p, 1, 2)},
		{"a tag that does not name the revision", retractOf(ns.Name, p, 1, 2, "canary", "stable")},
	}

	for i := range cases {
		err := s.Profiles.Retract(t.Context(), cases[i].retract, ns.Fence(), entries(ns.Name, "profile:manage"))
		wantErr(t, cases[i].name, err, profile.ErrConflict)
	}

	wantTags(t, s, ns.Name, p, "stable=1")

	retract(t, s, ns, retractOf(ns.Name, p, 1, 2, "stable"))

	err := s.Profiles.Retract(t.Context(), retractOf(ns.Name, p, 1, 3), ns.Fence(),
		entries(ns.Name, "profile:manage"))
	wantErr(t, "a second retract of the revision", err, profile.ErrConflict)
}

func testRetractInvalid(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)
	retract(t, s, ns, retractOf(ns.Name, p, 1, 2))

	noReason := retractOf(ns.Name, p, 2, 3)
	noReason.Record.Reason = ""
	noAuthor := retractOf(ns.Name, p, 2, 3)
	noAuthor.Record.By = ""
	otherNamespace := retractOf(ns.Name, p, 2, 3)
	otherNamespace.Namespace = "globex"

	cases := []struct {
		name    string
		retract profile.Retract
		want    error
	}{
		{"no reason", noReason, profile.ErrInvalid},
		{"no author", noAuthor, profile.ErrInvalid},
		{"the revision replaces itself", retractOf(ns.Name, p, 2, 2), profile.ErrInvalid},
		{"no replacement", retractOf(ns.Name, p, 2, 0), profile.ErrInvalid},
		{"revision 0", retractOf(ns.Name, p, 0, 2), profile.ErrInvalid},
		{"a retracted replacement", retractOf(ns.Name, p, 2, 1), profile.ErrInvalid},
		{"the tag latest", retractOf(ns.Name, p, 2, 3, profile.TagLatest), profile.ErrInvalid},
		{"a namespace that the fence does not name", otherNamespace, profile.ErrInvalid},
		{"a replacement that does not exist", retractOf(ns.Name, p, 2, 9), profile.ErrNotFound},
	}

	for i := range cases {
		err := s.Profiles.Retract(t.Context(), cases[i].retract, ns.Fence(), entries(ns.Name, "profile:manage"))
		wantErr(t, cases[i].name, err, cases[i].want)
	}

	r, err := s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 2, Tag: ""})
	if err != nil || r.Retracted != nil {
		t.Errorf("revision 2 = %+v, %v, want it not retracted", r.Retracted, err)
	}
}

func testRetractTagRefused(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)
	setTag(t, s, ns, tagMove(ns.Name, p, "stable", 0, 2))
	retract(t, s, ns, retractOf(ns.Name, p, 1, 2))

	err := s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "canary", 0, 1), ns.Fence(),
		entries(ns.Name, "profile:write"))
	wantErr(t, "a new tag on a retracted revision", err, profile.ErrInvalid)

	err = s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "stable", 2, 1), ns.Fence(),
		entries(ns.Name, "profile:write"))
	wantErr(t, "a move to a retracted revision", err, profile.ErrInvalid)

	wantTags(t, s, ns.Name, p, "stable=2")
}

func testRetractFenced(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)

	stale := ns.Fence()
	stale.FailoverVersion = ns.FailoverVersion - 1

	err := s.Profiles.Retract(t.Context(), retractOf(ns.Name, p, 1, 2), stale, entries(ns.Name, "profile:manage"))
	wantErr(t, "Retract with a stale fence", err, namespace.ErrFenced)

	bad := entry(ns.Name, "profile:manage")
	bad.Subject = ""

	err = s.Profiles.Retract(t.Context(), retractOf(ns.Name, p, 1, 2), ns.Fence(), []audit.Entry{bad})
	wantErr(t, "Retract with an invalid entry", err, audit.ErrInvalidEntry)

	r, err := s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 1, Tag: ""})
	if err != nil || r.Retracted != nil {
		t.Errorf("revision 1 = %+v, %v, want it not retracted", r.Retracted, err)
	}
}
