package profiletest

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// tagCases are the cases of Store.Tags, Store.SetTag and a read by a tag.
func tagCases() []struct {
	name string
	test func(t *testing.T, s Store)
} {
	return []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"a tag is created, moved, read and deleted", testTagLifecycle},
		{"a tag move on a stale revision is a conflict and changes nothing", testTagStale},
		{"a tag of an unknown profile or revision is not found", testTagNotFound},
		{"a tag move that is not valid is refused and changes nothing", testTagInvalid},
		{"a profile holds at most the limit of tags besides latest", testTagLimit},
		{"a stale fence or a bad audit entry refuses a tag move", testTagFenced},
		{"a tag move appends its audit entry", testTagAudited},
		{"a stored tag name that is not valid fails the read", testTagStoredNameInvalid},
	}
}

// tagMove is a move of the tag name of p from one revision to another.
func tagMove(ns namespace.Name, p profile.Profile, name profile.TagName, from, to int) profile.TagMove {
	return profile.TagMove{
		Namespace: ns, Profile: p.ID, Name: name, From: from, To: to, By: subject,
		At: epoch().Add(time.Minute),
	}
}

// setTag moves a tag and fails the test on an error.
func setTag(t *testing.T, s Store, ns namespace.Namespace, m profile.TagMove) {
	t.Helper()

	if err := s.Profiles.SetTag(t.Context(), m, ns.Fence(), entries(ns.Name, "profile:write")); err != nil {
		t.Fatalf("SetTag(%s %d -> %d): %v", m.Name, m.From, m.To, err)
	}
}

// wantTags checks the tags of p, by name and revision, in order.
func wantTags(t *testing.T, s Store, ns namespace.Name, p profile.Profile, want ...string) {
	t.Helper()

	got, err := s.Profiles.Tags(t.Context(), ns, p.ID)
	if err != nil {
		t.Fatalf("Tags: %v", err)
	}

	names := make([]string, 0, len(got))
	for _, tag := range got {
		names = append(names, fmt.Sprintf("%s=%d", tag.Name, tag.Revision))
	}

	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Errorf("tags = %v, want %v", names, want)
	}
}

// threeRevisions creates a profile with three revisions.
func threeRevisions(t *testing.T, s Store, ns namespace.Namespace) profile.Profile {
	t.Helper()

	p := create(t, s, ns, "aws-prod")
	p = save(t, s, ns, p, doc+"  two: 2\n")

	return save(t, s, ns, p, doc+"  three: 3\n")
}

func testTagLifecycle(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)

	setTag(t, s, ns, tagMove(ns.Name, p, "stable", 0, 1))
	setTag(t, s, ns, tagMove(ns.Name, p, "canary", 0, 3))
	wantTags(t, s, ns.Name, p, "canary=3", "stable=1")

	got, err := s.Profiles.Tags(t.Context(), ns.Name, p.ID)
	if err != nil || len(got) != 2 || got[1].UpdatedBy != subject || !got[1].UpdatedAt.Equal(epoch().Add(time.Minute)) {
		t.Errorf("tags = %+v, %v, want stable set by %s at the time of the move", got, err, subject)
	}

	rev, err := s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 0, Tag: "stable"})
	if err != nil || rev.Number != 1 {
		t.Errorf("Revision(@stable) = %d, %v, want 1", rev.Number, err)
	}

	rev, err = s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 0, Tag: profile.TagLatest})
	if err != nil || rev.Number != 3 {
		t.Errorf("Revision(@latest) = %d, %v, want 3", rev.Number, err)
	}

	setTag(t, s, ns, tagMove(ns.Name, p, "stable", 1, 2))
	wantTags(t, s, ns.Name, p, "canary=3", "stable=2")

	setTag(t, s, ns, tagMove(ns.Name, p, "canary", 3, 0))
	wantTags(t, s, ns.Name, p, "stable=2")

	_, err = s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 0, Tag: "canary"})
	wantErr(t, "Revision of a deleted tag", err, profile.ErrNotFound)
}

func testTagStale(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)
	setTag(t, s, ns, tagMove(ns.Name, p, "stable", 0, 1))

	cases := []struct {
		name string
		move profile.TagMove
	}{
		{"create of a tag that exists", tagMove(ns.Name, p, "stable", 0, 2)},
		{"move from a revision that the tag does not name", tagMove(ns.Name, p, "stable", 3, 2)},
		{"move of a tag that does not exist", tagMove(ns.Name, p, "canary", 1, 2)},
		{"delete from a revision that the tag does not name", tagMove(ns.Name, p, "stable", 2, 0)},
	}

	for _, tc := range cases {
		err := s.Profiles.SetTag(t.Context(), tc.move, ns.Fence(), entries(ns.Name, "profile:write"))
		wantErr(t, tc.name, err, profile.ErrConflict)
	}

	wantTags(t, s, ns.Name, p, "stable=1")
}

func testTagNotFound(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)
	gone := create(t, s, ns, "gone")
	remove(t, s, ns, gone)

	err := s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "stable", 0, 4), ns.Fence(),
		entries(ns.Name, "profile:write"))
	wantErr(t, "SetTag to a revision that does not exist", err, profile.ErrNotFound)

	err = s.Profiles.SetTag(t.Context(), tagMove(ns.Name, gone, "stable", 0, 1), ns.Fence(),
		entries(ns.Name, "profile:write"))
	wantErr(t, "SetTag on a deleted profile", err, profile.ErrNotFound)

	_, err = s.Profiles.Tags(t.Context(), ns.Name, gone.ID)
	wantErr(t, "Tags of a deleted profile", err, profile.ErrNotFound)

	_, err = s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 0, Tag: "never"})
	wantErr(t, "Revision of an unknown tag", err, profile.ErrNotFound)

	other := newNamespace(t, s, "globex")
	_, err = s.Profiles.Tags(t.Context(), other.Name, p.ID)
	wantErr(t, "Tags in another namespace", err, profile.ErrNotFound)

	wantTags(t, s, ns.Name, p)
}

func testTagInvalid(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)
	setTag(t, s, ns, tagMove(ns.Name, p, "stable", 0, 1))

	noBy := tagMove(ns.Name, p, "canary", 0, 1)
	noBy.By = ""
	otherNamespace := tagMove(ns.Name, p, "canary", 0, 1)
	otherNamespace.Namespace = "globex"

	cases := []struct {
		name string
		move profile.TagMove
	}{
		{"latest", tagMove(ns.Name, p, profile.TagLatest, 0, 1)},
		{"delete of latest", tagMove(ns.Name, p, profile.TagLatest, 3, 0)},
		{"a name that starts with a digit", tagMove(ns.Name, p, "1st", 0, 1)},
		{"an upper case name", tagMove(ns.Name, p, "Stable", 0, 1)},
		{"an empty name", tagMove(ns.Name, p, "", 0, 1)},
		{"a name of 64 characters", tagMove(ns.Name, p, profile.TagName(strings.Repeat("a", 64)), 0, 1)},
		{"a move that changes nothing", tagMove(ns.Name, p, "stable", 1, 1)},
		{"a negative revision", tagMove(ns.Name, p, "canary", 0, -1)},
		{"no author", noBy},
		{"a namespace that the fence does not name", otherNamespace},
	}

	for _, tc := range cases {
		err := s.Profiles.SetTag(t.Context(), tc.move, ns.Fence(), entries(ns.Name, "profile:write"))
		wantErr(t, tc.name, err, profile.ErrInvalid)
	}

	both := profile.At{Number: 1, Tag: "stable"}
	_, err := s.Profiles.Revision(t.Context(), ns.Name, p.ID, both)
	wantErr(t, "Revision with a number and a tag", err, profile.ErrInvalid)

	_, err = s.Profiles.Revision(t.Context(), ns.Name, p.ID, profile.At{Number: 0, Tag: "Bad"})
	wantErr(t, "Revision with a tag name that is not valid", err, profile.ErrInvalid)

	wantTags(t, s, ns.Name, p, "stable=1")
}

func testTagLimit(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)

	for i := range profile.MaxTags {
		setTag(t, s, ns, tagMove(ns.Name, p, profile.TagName(fmt.Sprintf("t%02d", i)), 0, 1))
	}

	err := s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "extra", 0, 1), ns.Fence(),
		entries(ns.Name, "profile:write"))
	wantErr(t, "a tag above the limit", err, profile.ErrLimit)

	// A move of a tag that exists is not a new tag.
	setTag(t, s, ns, tagMove(ns.Name, p, "t00", 1, 2))

	got, err := s.Profiles.Tags(t.Context(), ns.Name, p.ID)
	if err != nil || len(got) != profile.MaxTags {
		t.Errorf("tags after the refused create = %d, %v, want %d", len(got), err, profile.MaxTags)
	}
}

func testTagFenced(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)

	stale := ns.Fence()
	stale.FailoverVersion = ns.FailoverVersion - 1

	err := s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "stable", 0, 1), stale,
		entries(ns.Name, "profile:write"))
	wantErr(t, "SetTag with a stale fence", err, namespace.ErrFenced)

	bad := entry(ns.Name, "profile:write")
	bad.Subject = ""

	err = s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "stable", 0, 1), ns.Fence(), []audit.Entry{bad})
	wantErr(t, "SetTag with an invalid entry", err, audit.ErrInvalidEntry)

	err = s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "stable", 0, 1), ns.Fence(), nil)
	wantErr(t, "SetTag with no entry", err, profile.ErrInvalid)

	wantTags(t, s, ns.Name, p)
}

func testTagAudited(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := threeRevisions(t, s, ns)

	e := entry(ns.Name, "profile:write")
	e.Reason = "tag stable"

	err := s.Profiles.SetTag(t.Context(), tagMove(ns.Name, p, "stable", 0, 1), ns.Fence(), []audit.Entry{e})
	if err != nil {
		t.Fatalf("SetTag: %v", err)
	}

	l, err := s.Audit.List(t.Context(), ns.Name, audit.Page{Size: bigPage, Before: 0})
	if err != nil {
		t.Fatalf("audit List: %v", err)
	}

	if len(l.Entries) == 0 || l.Entries[0].Reason != "tag stable" {
		t.Errorf("newest audit entry = %+v, want the entry of the tag move", l.Entries)
	}
}

// testTagStoredNameInvalid renames a stored tag to a name that the service
// refuses, as a hostile restored row can. The read of the tags fails closed
// with ErrInvalid and answers no tag.
func testTagStoredNameInvalid(t *testing.T, s Store) {
	t.Helper()

	if s.RenameTag == nil {
		t.Skip("the store has no raw write of a tag")
	}

	for i, bad := range []string{"1st", "Stable", "a b", "a/b"} {
		ns := newNamespace(t, s, fmt.Sprintf("acme%d", i))
		p := threeRevisions(t, s, ns)
		setTag(t, s, ns, tagMove(ns.Name, p, "stable", 0, 1))

		s.RenameTag(t, p.ID, "stable", bad)

		got, err := s.Profiles.Tags(t.Context(), ns.Name, p.ID)
		if !errors.Is(err, profile.ErrInvalid) || got != nil {
			t.Errorf("Tags with the stored tag %q = %v, %v, want no tag and %v", bad, got, err, profile.ErrInvalid)
		}
	}
}
