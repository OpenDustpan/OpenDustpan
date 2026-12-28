package profiletest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// lifecycleCases are the cases of the soft delete, the restore, the list of
// deleted profiles, the purge and the settings.
func lifecycleCases() []struct {
	name string
	test func(t *testing.T, s Store)
} {
	return []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"a restore in the recovery window brings the profile back", testRestoreInWindow},
		{"a restore names the newest revision of the deleted profile", testRestoreNewest},
		{"a restore after the window or after a purge is not found", testRestoreAfterWindow},
		{"a restore onto a name in use is a conflict that names the live profile", testRestoreNameTaken},
		{"a restore of a live, unknown or foreign profile is not found", testRestoreNotDeleted},
		{"a restore of a profile that reads a deleted profile is a conflict", testRestoreReadsDeleted},
		{"a restore of a profile that reads a purged profile is a conflict", testRestoreReadsPurged},
		{"a delete of a profile that a live profile reads is in use", testDeleteInUse},
		{"deletion protection refuses each delete until it is off", testDeletionProtection},
		{"a delete needs a purge time after the delete", testDeletePurgeAfter},
		{"a stale fence refuses restore, purge and settings", testLifecycleFenced},
		{"deleted profiles list by name and page", testListDeleted},
		{"expired profiles list across namespaces, the oldest end first", testExpired},
		{"expired profiles with the same end page by namespace, then by ID", testExpiredTies},
		{"a purge before the end of the window changes nothing", testPurgeEarly},
		{"a purge leaves no revision, no read and no data key", testPurgeLeavesNothing},
		{"settings on a stale or unknown profile are refused", testSettingsRefused},
	}
}

// restoreTime is a time in the recovery window of a profile that the suite
// deletes at the epoch.
func restoreTime() time.Time { return epoch().Add(time.Hour) }

// entriesAt is the audit entries of a write at the time at.
func entriesAt(ns namespace.Name, action string, at time.Time) []audit.Entry {
	e := entry(ns, action)
	e.At = at

	return []audit.Entry{e}
}

// restore restores the profile id with the newest revision that the store
// reads for it, or with revision 1 when the store finds no deleted profile.
func restore(s Store, ns namespace.Namespace, id profile.ID, at time.Time) (profile.Profile, error) {
	latest := 1
	if _, r, err := s.Profiles.DeletedNewest(context.Background(), ns.Name, id, at); err == nil {
		latest = r.Number
	}

	return s.Profiles.Restore(
		context.Background(), anchor(ns.Name, id, latest), ns.Fence(), entriesAt(ns.Name, "profile:manage", at),
	)
}

func purge(s Store, ns namespace.Namespace, id profile.ID, dueBy time.Time) error {
	return s.Profiles.Purge(
		context.Background(), anchor(ns.Name, id, 0), dueBy, ns.Fence(), entriesAt(ns.Name, "profile:purge", dueBy),
	)
}

func setProtection(t *testing.T, s Store, ns namespace.Namespace, p profile.Profile, on bool) profile.Profile {
	t.Helper()

	got, err := s.Profiles.SetSettings(t.Context(), anchor(ns.Name, p.ID, 0),
		profile.Settings{DeletionProtection: on}, ns.Fence(), entries(ns.Name, "profile:manage"))
	if err != nil {
		t.Fatalf("SetSettings(%t): %v", on, err)
	}

	return got
}

// listDeleted reads every deleted profile of ns in one page.
func listDeleted(t *testing.T, s Store, ns namespace.Name) []profile.Deleted {
	t.Helper()

	page, err := s.Profiles.ListDeleted(t.Context(), profile.DeletedFilter{
		Namespace: ns, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: bigPage,
	})
	if err != nil {
		t.Fatalf("ListDeleted: %v", err)
	}

	return page.Profiles
}

func testRestoreInWindow(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "payments/aws-prod")
	p = save(t, s, ns, p, doc)
	p = setProtection(t, s, ns, p, false)
	remove(t, s, ns, p)

	deleted := listDeleted(t, s, ns.Name)
	if len(deleted) != 1 || deleted[0].ID != p.ID || deleted[0].Name != p.Name ||
		!deleted[0].DeletedAt.Equal(epoch()) || !deleted[0].PurgeAfter.Equal(purgeAfter()) {
		t.Fatalf("deleted profiles = %+v, want %s deleted at the epoch, purged after %s", deleted, p.ID, purgeAfter())
	}

	before := auditCount(t, s, ns.Name)

	got, err := restore(s, ns, p.ID, restoreTime())
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}

	if got.ID != p.ID || got.Name != p.Name || got.Latest != secondRevision {
		t.Errorf("Restore = %+v, want %s %s at revision 2", got, p.ID, p.Name)
	}

	wantRestored(t, s, ns, p)

	if after := auditCount(t, s, ns.Name); after != before+1 {
		t.Errorf("audit entries = %d, want %d", after, before+1)
	}
}

// wantRestored checks that p is live with its two revisions, and that no
// deleted profile is left.
func wantRestored(t *testing.T, s Store, ns namespace.Namespace, p profile.Profile) {
	t.Helper()

	read, err := s.Profiles.Get(t.Context(), ns.Name, profile.RefByName(p.Name))
	if err != nil || read.ID != p.ID {
		t.Fatalf("Get after restore = %+v, %v, want %s", read, err, p.ID)
	}

	revs, err := s.Profiles.Revisions(t.Context(), ns.Name, p.ID, 0, bigPage)
	if err != nil || len(revs) != secondRevision {
		t.Errorf("Revisions after restore = %d, %v, want 2", len(revs), err)
	}

	if left := listDeleted(t, s, ns.Name); len(left) != 0 {
		t.Errorf("deleted profiles after restore = %+v, want none", left)
	}
}

func testRestoreAfterWindow(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")
	remove(t, s, ns, p)

	_, _, err := s.Profiles.DeletedNewest(t.Context(), ns.Name, p.ID, purgeAfter())
	wantErr(t, "read the newest revision at the end of the window", err, profile.ErrNotFound)

	_, err = restore(s, ns, p.ID, purgeAfter())
	wantErr(t, "restore at the end of the window", err, profile.ErrNotFound)

	if left := listDeleted(t, s, ns.Name); len(left) != 1 {
		t.Fatalf("deleted profiles after a late restore = %+v, want the profile", left)
	}

	if err = purge(s, ns, p.ID, purgeAfter()); err != nil {
		t.Fatalf("Purge: %v", err)
	}

	_, err = restore(s, ns, p.ID, restoreTime())
	wantErr(t, "restore after a purge", err, profile.ErrNotFound)
}

func testRestoreNameTaken(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")
	remove(t, s, ns, p)

	live := create(t, s, ns, "aws-prod")
	before := auditCount(t, s, ns.Name)

	_, err := restore(s, ns, p.ID, restoreTime())
	wantErr(t, "restore onto a name in use", err, profile.ErrConflict)

	if err != nil && !strings.Contains(err.Error(), string(live.ID)) {
		t.Errorf("restore error = %q, want the ID of the live profile %s", err, live.ID)
	}

	if after := auditCount(t, s, ns.Name); after != before {
		t.Errorf("audit entries after a refused restore = %d, want %d", after, before)
	}

	if left := listDeleted(t, s, ns.Name); len(left) != 1 || left[0].ID != p.ID {
		t.Errorf("deleted profiles after a refused restore = %+v, want %s", left, p.ID)
	}
}

func testRestoreNotDeleted(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	other := newNamespace(t, s, "other")
	live := create(t, s, ns, "aws-prod")
	gone := create(t, s, other, "aws-prod")
	remove(t, s, other, gone)

	cases := []struct {
		name string
		id   profile.ID
	}{
		{"a live profile", live.ID},
		{"an unknown profile", profile.NewID()},
		{"a deleted profile of another namespace", gone.ID},
	}

	for _, tc := range cases {
		_, err := restore(s, ns, tc.id, restoreTime())
		wantErr(t, "restore of "+tc.name, err, profile.ErrNotFound)
	}

	err := purge(s, ns, live.ID, purgeAfter())
	wantErr(t, "purge of a live profile", err, profile.ErrNotFound)

	err = purge(s, ns, gone.ID, purgeAfter())
	wantErr(t, "purge of a profile of another namespace", err, profile.ErrNotFound)
}

// testRestoreNewest checks that a caller can read what a restore brings back,
// and that a restore with another revision changes nothing.
func testRestoreNewest(t *testing.T, s Store) {
	t.Helper()

	ns, other := newNamespace(t, s, "acme"), newNamespace(t, s, "other")
	p := save(t, s, ns, create(t, s, ns, "aws-prod"), doc)

	newest := func(ns namespace.Name, id profile.ID) error {
		_, _, err := s.Profiles.DeletedNewest(t.Context(), ns, id, restoreTime())

		return err
	}

	wantErr(t, "newest revision of a live profile", newest(ns.Name, p.ID), profile.ErrNotFound)
	remove(t, s, ns, p)
	wantErr(t, "newest revision in another namespace", newest(other.Name, p.ID), profile.ErrNotFound)
	wantErr(t, "newest revision of an unknown profile", newest(ns.Name, profile.NewID()), profile.ErrNotFound)

	got, r, err := s.Profiles.DeletedNewest(t.Context(), ns.Name, p.ID, restoreTime())
	if err != nil || got.ID != p.ID || got.Name != p.Name || r.Number != 2 || string(r.Document) != doc {
		t.Fatalf("DeletedNewest = %+v, %+v, %v, want revision 2 of %s", got, r, err, p.ID)
	}

	for latest, want := range map[int]error{0: profile.ErrInvalid, 1: profile.ErrConflict, 3: profile.ErrConflict} {
		_, err = s.Profiles.Restore(t.Context(), anchor(ns.Name, p.ID, latest), ns.Fence(),
			entriesAt(ns.Name, "profile:manage", restoreTime()))
		wantErr(t, "restore with revision "+strconv.Itoa(latest), err, want)
	}

	if left := listDeleted(t, s, ns.Name); len(left) != 1 {
		t.Fatalf("deleted profiles after refused restores = %+v, want 1", left)
	}

	if _, err = restore(s, ns, p.ID, restoreTime()); err != nil {
		t.Errorf("restore with the newest revision: %v", err)
	}

	wantErr(t, "newest revision after the restore", newest(ns.Name, p.ID), profile.ErrNotFound)
}

func testRestoreReadsDeleted(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	base := create(t, s, ns, "shared")
	app := createReading(t, s, ns, "app", base.ID)

	remove(t, s, ns, app)
	remove(t, s, ns, base)

	_, err := restore(s, ns, app.ID, restoreTime())
	wantErr(t, "restore of a profile that reads a deleted profile", err, profile.ErrConflict)

	if err != nil && !strings.Contains(err.Error(), string(base.ID)) {
		t.Errorf("restore error = %q, want the ID of the deleted read %s", err, base.ID)
	}

	if _, err = restore(s, ns, base.ID, restoreTime()); err != nil {
		t.Fatalf("restore of the read profile: %v", err)
	}

	if _, err = restore(s, ns, app.ID, restoreTime()); err != nil {
		t.Errorf("restore after the read profile is back: %v", err)
	}
}

// testRestoreReadsPurged deletes a profile that imports shared, then deletes
// and purges shared. The purge removes the stored read, so the restore reads
// the document of the newest revision: it refuses the restore while shared
// is not live, and also when a new profile takes the name shared.
func testRestoreReadsPurged(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	base := create(t, s, ns, "shared")

	p, r := newProfile(ns.Name, "app")
	r.Document = []byte("schemaVersion: 1\nimports: [shared]\n")
	r.Reads = []profile.ID{base.ID}

	app, err := s.Profiles.Create(t.Context(), p, r, ns.Fence(), entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("create app: %v", err)
	}

	remove(t, s, ns, app)
	remove(t, s, ns, base)

	if err = purge(s, ns, base.ID, purgeAfter()); err != nil {
		t.Fatalf("purge shared: %v", err)
	}

	_, err = restore(s, ns, app.ID, restoreTime())
	wantErr(t, "restore of a profile that reads a purged profile", err, profile.ErrConflict)

	create(t, s, ns, "shared")

	_, err = restore(s, ns, app.ID, restoreTime())
	wantErr(t, "restore of a profile whose read name is now another profile", err, profile.ErrConflict)
}

func testDeleteInUse(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	base := create(t, s, ns, "shared")
	b := createReading(t, s, ns, "b-app", base.ID)
	a := createReading(t, s, ns, "a-app", base.ID)
	before := auditCount(t, s, ns.Name)

	err := s.Profiles.Delete(t.Context(), deletion(ns.Name, base.ID, 0), ns.Fence(),
		entries(ns.Name, "profile:manage"))
	wantErr(t, "delete of an imported profile", err, profile.ErrInUse)

	inUse, ok := errors.AsType[*profile.InUseError](err)
	if !ok || len(inUse.Referrers) != 2 || inUse.Referrers[0].ID != a.ID || inUse.Referrers[1].ID != b.ID {
		t.Fatalf("delete error = %v, want an InUseError that names %s and %s", err, a.Name, b.Name)
	}

	if after := auditCount(t, s, ns.Name); after != before {
		t.Errorf("audit entries after a refused delete = %d, want %d", after, before)
	}

	if _, err = s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(base.ID)); err != nil {
		t.Errorf("Get after a refused delete: %v", err)
	}

	saveReading(t, s, ns, a)
	remove(t, s, ns, b)

	err = s.Profiles.Delete(t.Context(), deletion(ns.Name, base.ID, 0), ns.Fence(), entries(ns.Name, "profile:manage"))
	if err != nil {
		t.Errorf("delete when no live newest revision reads it: %v", err)
	}
}

func testDeletionProtection(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")

	if p.DeletionProtection {
		t.Fatal("a new profile has deletion protection, want it off")
	}

	p = setProtection(t, s, ns, p, true)
	if !p.DeletionProtection {
		t.Fatal("SetSettings answered deletion protection off, want on")
	}

	read, err := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(p.ID))
	if err != nil || !read.DeletionProtection || read.Latest != 1 {
		t.Fatalf("Get = %+v, %v, want deletion protection on at revision 1", read, err)
	}

	err = s.Profiles.Delete(t.Context(), deletion(ns.Name, p.ID, 0), ns.Fence(), entries(ns.Name, "profile:manage"))
	wantErr(t, "delete with deletion protection", err, profile.ErrDeletionProtected)

	p = setProtection(t, s, ns, p, false)
	remove(t, s, ns, p)

	restored, err := restore(s, ns, p.ID, restoreTime())
	if err != nil || restored.DeletionProtection {
		t.Errorf("restore = %+v, %v, want deletion protection off", restored, err)
	}
}

func testDeletePurgeAfter(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")

	for _, at := range []time.Time{{}, epoch(), epoch().Add(-time.Hour)} {
		d := profile.Deletion{Anchor: anchor(ns.Name, p.ID, 0), PurgeAfter: at}

		err := s.Profiles.Delete(t.Context(), d, ns.Fence(), entries(ns.Name, "profile:manage"))
		wantErr(t, "delete with purge time "+at.String(), err, profile.ErrInvalid)
	}

	if _, err := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(p.ID)); err != nil {
		t.Errorf("Get after refused deletes: %v", err)
	}
}

func testLifecycleFenced(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")
	gone := create(t, s, ns, "gone")
	remove(t, s, ns, gone)

	stale := ns.Fence()
	stale.FailoverVersion = ns.FailoverVersion + 1

	_, err := s.Profiles.SetSettings(t.Context(), anchor(ns.Name, p.ID, 0),
		profile.Settings{DeletionProtection: true}, stale, entries(ns.Name, "profile:manage"))
	wantErr(t, "settings with a stale fence", err, namespace.ErrFenced)

	_, err = s.Profiles.Restore(t.Context(), anchor(ns.Name, gone.ID, 1), stale,
		entriesAt(ns.Name, "profile:manage", restoreTime()))
	wantErr(t, "restore with a stale fence", err, namespace.ErrFenced)

	err = s.Profiles.Purge(t.Context(), anchor(ns.Name, gone.ID, 0), purgeAfter(), stale,
		entriesAt(ns.Name, "profile:purge", purgeAfter()))
	wantErr(t, "purge with a stale fence", err, namespace.ErrFenced)

	read, err := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(p.ID))
	if err != nil || read.DeletionProtection {
		t.Errorf("Get after a fenced settings change = %+v, %v, want protection off", read, err)
	}

	if left := listDeleted(t, s, ns.Name); len(left) != 1 || left[0].ID != gone.ID {
		t.Errorf("deleted profiles after a fenced restore and purge = %+v, want %s", left, gone.ID)
	}
}

func testListDeleted(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	other := newNamespace(t, s, "other")
	foreign := create(t, s, other, "a")
	remove(t, s, other, foreign)

	for _, name := range []string{"c", "a", "b"} {
		remove(t, s, ns, create(t, s, ns, name))
	}

	again := create(t, s, ns, "a")
	remove(t, s, ns, again)
	create(t, s, ns, "a")

	got := pageDeleted(t, s, ns.Name, smallPage)

	if len(got) != 4 || got[0].Name != "a" || got[1].Name != "a" || got[2].Name != "b" || got[3].Name != "c" {
		t.Fatalf("deleted profiles = %+v, want two profiles a, then b and c", got)
	}

	if got[0].ID > got[1].ID {
		t.Errorf("deleted profiles of one name = %s, %s, want ID order", got[0].ID, got[1].ID)
	}

	_, err := s.Profiles.ListDeleted(t.Context(), profile.DeletedFilter{
		Namespace: ns.Name, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 0,
	})
	wantErr(t, "a limit of 0", err, profile.ErrInvalid)

	unknown, err := s.Profiles.ListDeleted(t.Context(), profile.DeletedFilter{
		Namespace: "unknown", After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 1,
	})
	if err != nil || len(unknown.Profiles) != 0 || unknown.Next != nil {
		t.Errorf("ListDeleted of an unknown namespace = %+v, %v, want an empty page", unknown, err)
	}
}

// pageDeleted reads every deleted profile of ns in pages of size.
func pageDeleted(t *testing.T, s Store, ns namespace.Name, size int) []profile.Deleted {
	t.Helper()

	var got []profile.Deleted

	after := profile.DeletedCursor{Name: "", ID: ""}

	for range bigPage {
		page, err := s.Profiles.ListDeleted(
			t.Context(),
			profile.DeletedFilter{Namespace: ns, After: after, Limit: size},
		)
		if err != nil {
			t.Fatalf("ListDeleted: %v", err)
		}

		got = append(got, page.Profiles...)

		if page.Next == nil {
			break
		}

		after = *page.Next
	}

	return got
}

func testExpired(t *testing.T, s Store) {
	t.Helper()

	acme := newNamespace(t, s, "acme")
	beta := newNamespace(t, s, "beta")
	late := create(t, s, acme, "late")
	early := create(t, s, beta, "early")
	kept := create(t, s, acme, "kept")

	deleteUntil(t, s, acme, late, epoch().Add(2*time.Hour))
	deleteUntil(t, s, beta, early, epoch().Add(time.Hour))
	deleteUntil(t, s, acme, kept, epoch().Add(longAfter))

	got, err := s.Profiles.Expired(t.Context(), epoch().Add(2*time.Hour), nil, bigPage)
	if err != nil {
		t.Fatalf("Expired: %v", err)
	}

	if len(got) != 2 || got[0].ID != early.ID || got[0].Namespace != beta.Name || got[1].ID != late.ID ||
		got[1].Namespace != acme.Name {
		t.Fatalf("Expired = %+v, want early of beta, then late of acme", got)
	}

	wantExpiredPages(t, s, early.ID, late.ID)

	for _, limit := range []int{0, profile.MaxPurgePage + 1} {
		_, err = s.Profiles.Expired(t.Context(), epoch(), nil, limit)
		wantErr(t, "Expired with a limit out of range", err, profile.ErrInvalid)
	}
}

// deleteUntil deletes p with a recovery window that ends at end.
func deleteUntil(t *testing.T, s Store, ns namespace.Namespace, p profile.Profile, end time.Time) {
	t.Helper()

	d := profile.Deletion{Anchor: anchor(ns.Name, p.ID, 0), PurgeAfter: end}
	if err := s.Profiles.Delete(t.Context(), d, ns.Fence(), entries(ns.Name, "profile:manage")); err != nil {
		t.Fatalf("Delete(%s): %v", p.Name, err)
	}
}

func testPurgeEarly(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")
	remove(t, s, ns, p)
	before := auditCount(t, s, ns.Name)

	err := purge(s, ns, p.ID, purgeAfter().Add(-time.Millisecond))
	wantErr(t, "purge in the window", err, profile.ErrNotFound)

	if after := auditCount(t, s, ns.Name); after != before {
		t.Errorf("audit entries after a refused purge = %d, want %d", after, before)
	}

	if s.Remnants(t, ns.Name, p.ID) == 0 {
		t.Error("a refused purge removed the rows of the profile")
	}
}

func testPurgeLeavesNothing(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	target := create(t, s, ns, "shared")
	keep := create(t, s, ns, "keep")
	reader := createReading(t, s, ns, "app", target.ID)
	reader = saveReading(t, s, ns, reader)

	putKey(t, s, ns, target.ID)
	putKey(t, s, ns, keep.ID)

	sessionID := putSession(t, s, ns, target.ID)
	setTag(t, s, ns, tagMove(ns.Name, target, "stable", 0, 1))
	setLabels(t, s, ns, labelChange(ns.Name, target, nil, labels("env=prod")))
	target = retractFirst(t, s, ns, target)

	remove(t, s, ns, target)
	beforeEntries := auditCount(t, s, ns.Name)

	if s.Remnants(t, ns.Name, target.ID) == 0 {
		t.Fatal("Remnants = 0 before the purge, want the rows of the profile")
	}

	if err := purge(s, ns, target.ID, purgeAfter()); err != nil {
		t.Fatalf("Purge: %v", err)
	}

	if n := s.Remnants(t, ns.Name, target.ID); n != 0 {
		t.Errorf("Remnants after the purge = %d, want 0", n)
	}

	if _, err := s.Keys.GetKey(t.Context(), scope(t, ns.Name, target.ID)); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("data key after the purge: error = %v, want ErrKeyNotFound", err)
	}

	if _, err := s.Keys.GetKey(t.Context(), scope(t, ns.Name, keep.ID)); err != nil {
		t.Errorf("data key of another profile after the purge: %v", err)
	}

	first, err := s.Profiles.Revision(t.Context(), ns.Name, reader.ID, profile.At{Number: 1, Tag: ""})
	if err != nil || len(first.Reads) != 0 {
		t.Errorf("revision 1 of the reader after the purge = %v, %v, want no reads", first.Reads, err)
	}

	if sessionID != "" && HasOpenSession(t, s, ns.Name.String(), sessionID) {
		t.Errorf("open session %s of the purged profile is still in the store", sessionID)
	}

	if after := auditCount(t, s, ns.Name); after != beforeEntries+1 {
		t.Errorf("audit entries after the purge = %d, want %d: the purge keeps the old entries", after, beforeEntries+1)
	}

	if left := listDeleted(t, s, ns.Name); len(left) != 0 {
		t.Errorf("deleted profiles after the purge = %+v, want none", left)
	}

	err = purge(s, ns, target.ID, purgeAfter())
	wantErr(t, "a second purge", err, profile.ErrNotFound)
}

func scope(t *testing.T, ns namespace.Name, id profile.ID) secret.Scope {
	t.Helper()

	sc, err := secret.NewScope(ns, string(id))
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}

	return sc
}

// putKey stores a data key of the scope of the profile id.
func putKey(t *testing.T, s Store, ns namespace.Namespace, id profile.ID) {
	t.Helper()

	k := secret.WrappedKey{
		CreatedAt: epoch(), Scope: scope(t, ns.Name, id), WrapperID: "builtin:test", Ciphertext: []byte("wrapped"),
	}

	if _, err := s.Keys.CreateKey(t.Context(), k, ns.Fence()); err != nil {
		t.Fatalf("CreateKey(%s): %v", id, err)
	}
}

// putSession stores one open session of the profile id and returns its ID,
// or "" for a store with no Sessions.
func putSession(t *testing.T, s Store, ns namespace.Namespace, id profile.ID) string {
	t.Helper()

	if s.Sessions == nil {
		return ""
	}

	sess := makeSession(t, sessionSpec{
		ns: ns.Name, root: id, id: profile.NewSessionID(), owner: subject, start: epoch(), length: time.Hour,
	})

	if err := s.Sessions.Put(t.Context(), sess, ns.Fence(), openEntries(ns.Name)); err != nil {
		t.Fatalf("Put session: %v", err)
	}

	return sess.ID()
}

func testSettingsRefused(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")
	gone := create(t, s, ns, "gone")
	remove(t, s, ns, gone)
	before := auditCount(t, s, ns.Name)

	on := profile.Settings{DeletionProtection: true}

	_, err := s.Profiles.SetSettings(t.Context(), anchor(ns.Name, p.ID, secondRevision), on, ns.Fence(),
		entries(ns.Name, "profile:manage"))
	wantErr(t, "settings on a stale revision", err, profile.ErrConflict)

	_, err = s.Profiles.SetSettings(t.Context(), anchor(ns.Name, gone.ID, 0), on, ns.Fence(),
		entries(ns.Name, "profile:manage"))
	wantErr(t, "settings of a deleted profile", err, profile.ErrNotFound)

	_, err = s.Profiles.SetSettings(t.Context(), anchor(ns.Name, profile.NewID(), 0), on, ns.Fence(),
		entries(ns.Name, "profile:manage"))
	wantErr(t, "settings of an unknown profile", err, profile.ErrNotFound)

	if after := auditCount(t, s, ns.Name); after != before {
		t.Errorf("audit entries after refused settings = %d, want %d", after, before)
	}

	got, err := s.Profiles.SetSettings(t.Context(), anchor(ns.Name, p.ID, 1), on, ns.Fence(),
		entries(ns.Name, "profile:manage"))
	if err != nil || !got.DeletionProtection || got.Latest != 1 {
		t.Errorf("settings at the newest revision = %+v, %v, want protection on at revision 1", got, err)
	}
}

// retractFirst saves a second revision of p and retracts revision 1, whose
// tag stable moves to revision 2. It returns p after the save.
func retractFirst(t *testing.T, s Store, ns namespace.Namespace, p profile.Profile) profile.Profile {
	t.Helper()

	p = save(t, s, ns, p, "second")

	r := profile.Retract{
		Namespace: ns.Name, Profile: p.ID, Number: 1, Latest: p.Latest, Tags: []profile.TagName{"stable"},
		Record: profile.Retraction{Replacement: 2, Reason: "retracted", By: subject, At: epoch()},
	}
	if err := s.Profiles.Retract(t.Context(), r, ns.Fence(), entries(ns.Name, "profile:manage")); err != nil {
		t.Fatalf("retract revision 1 of %s: %v", p.Name, err)
	}

	return p
}

// wantExpiredPages reads the expired profiles at two hours after the epoch,
// one at a time: first, then second after it, then none.
func wantExpiredPages(t *testing.T, s Store, first, second profile.ID) {
	t.Helper()

	now := epoch().Add(2 * time.Hour)

	page, err := s.Profiles.Expired(t.Context(), now, nil, 1)
	if err != nil || len(page) != 1 || page[0].ID != first {
		t.Fatalf("Expired with limit 1 = %+v, %v, want %s", page, err, first)
	}

	page, err = s.Profiles.Expired(t.Context(), now, profile.ExpiredCursorOf(&page[0]), 1)
	if err != nil || len(page) != 1 || page[0].ID != second {
		t.Fatalf("Expired after %s = %+v, %v, want %s", first, page, err, second)
	}

	page, err = s.Profiles.Expired(t.Context(), now, profile.ExpiredCursorOf(&page[0]), 1)
	if err != nil || len(page) != 0 {
		t.Errorf("Expired after %s = %+v, %v, want no profile", second, page, err)
	}
}

// testExpiredTies deletes two profiles of acme and one of beta with the same
// end of the window, and reads them one at a time: the cursor breaks the tie
// by the name of the namespace, then by the ID, and skips no profile.
func testExpiredTies(t *testing.T, s Store) {
	t.Helper()

	acme := newNamespace(t, s, "acme")
	beta := newNamespace(t, s, "beta")
	end := epoch().Add(time.Hour)
	want := make([]profile.ID, 0, 3)

	for _, name := range []string{"one", "two"} {
		p := create(t, s, acme, name)
		deleteUntil(t, s, acme, p, end)
		want = append(want, p.ID)
	}

	slices.Sort(want)

	b := create(t, s, beta, "three")
	deleteUntil(t, s, beta, b, end)
	want = append(want, b.ID)

	var (
		got   []profile.ID
		after *profile.ExpiredCursor
	)

	for range len(want) + 1 {
		page, err := s.Profiles.Expired(t.Context(), end, after, 1)
		if err != nil {
			t.Fatalf("Expired: %v", err)
		}

		if len(page) == 0 {
			break
		}

		got = append(got, page[0].ID)
		after = profile.ExpiredCursorOf(&page[0])
	}

	if !slices.Equal(got, want) {
		t.Errorf("expired profiles one at a time = %v, want %v", got, want)
	}
}
