package accesstest

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func lockEntry(ns namespace.Name, t time.Time) audit.Entry {
	return audit.Entry{
		At:            t,
		Namespace:     ns,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "ip-allowlist.lock-applied",
		Object:        "namespace:" + ns.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

func hasLockEntry(entries []audit.Entry) bool {
	for i := range entries {
		if entries[i].Action == "ip-allowlist.lock-applied" {
			return true
		}
	}
	return false
}

// hasEntryOfObject reports whether entries holds an entry with the object.
func hasEntryOfObject(entries []audit.Entry, object string) bool {
	for i := range entries {
		if entries[i].Object == object {
			return true
		}
	}

	return false
}

func testCreateNamespaceWithGrantRecordingCommits(t *testing.T, s access.Store) {
	t.Helper()

	rc, ok := s.(access.RecordingCreator)
	if !ok {
		t.Skip("store does not implement access.RecordingCreator")
	}
	nsStore, ok := s.(namespace.Store)
	if !ok {
		t.Skip("store does not implement namespace.Store")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := newNamespace(namespace.Name("acme"))
	g := newGrant("grt-acme", principalSubject("admin"), access.RoleNamespaceAdmin, identity.NamespaceObject(ns.Name))
	rec := audit.Conditional{Entry: lockEntry(ns.Name, at(10)), Differs: differAlways}

	initial := access.NamespaceGrants{Grants: []access.Grant{g}, Default: nil}
	if err := rc.CreateNamespaceWithGrantsRecording(t.Context(), ns, initial, entry(), rec); err != nil {
		t.Fatalf("CreateNamespaceWithGrantsRecording: %v", err)
	}
	if _, err := nsStore.GetNamespace(context.Background(), ns.Name); err != nil {
		t.Fatalf("GetNamespace: %v", err)
	}

	listing, err := aud.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !hasLockEntry(listing.Entries) {
		t.Fatalf("conditional entry not found in %+v", listing.Entries)
	}
	// The chain of the new namespace holds the entry of the creator grant too.
	if !hasEntryOfObject(listing.Entries, access.GrantRef(g)) {
		t.Fatalf("entry of the creator grant %q not found in %+v", access.GrantRef(g), listing.Entries)
	}
}

func testCreateNamespaceWithGrantRecordingHousekeeping(t *testing.T, s access.Store) {
	t.Helper()

	rc, ok := s.(access.RecordingCreator)
	if !ok {
		t.Skip("store does not implement access.RecordingCreator")
	}
	nsStore, ok := s.(namespace.Store)
	if !ok {
		t.Skip("store does not implement namespace.Store")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := newNamespace(namespace.Name("acme"))
	g := newGrant("grt-acme", principalSubject("admin"), access.RoleNamespaceAdmin, identity.NamespaceObject(ns.Name))
	rec := audit.Conditional{Entry: lockEntry(ns.Name, at(10)), Differs: differAlways}

	d := newNamespaceDefault(ns.Name)
	grants := append([]access.Grant{g}, housekeepingNamespaceGrants(ns)...)
	initial := access.NamespaceGrants{Grants: grants, Default: d}
	if err := rc.CreateNamespaceWithGrantsRecording(t.Context(), ns, initial, d.Entry, rec); err != nil {
		t.Fatalf("CreateNamespaceWithGrantsRecording: %v", err)
	}
	if _, err := nsStore.GetNamespace(t.Context(), ns.Name); err != nil {
		t.Fatalf("GetNamespace: %v", err)
	}

	wantDefaultCollection(t, s, d)
	wantDefaultRules(t, s, ns.Name, d)
	listing, err := aud.List(t.Context(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !hasLockEntry(listing.Entries) {
		t.Fatalf("conditional entry not found in %+v", listing.Entries)
	}
	for i := range grants {
		got, getErr := s.GetGrant(t.Context(), grants[i].ID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		assertGrant(t, got, grants[i])
		if !hasEntryOfObject(listing.Entries, access.GrantRef(got)) {
			t.Fatalf("missing audit entry for %s", got.ID)
		}
	}
}

func testCreateNamespaceWithGrantRecordingRollbackOnAppendFailure(t *testing.T, s access.Store) {
	t.Helper()

	rc, ok := s.(access.RecordingCreator)
	if !ok {
		t.Skip("store does not implement access.RecordingCreator")
	}
	nsStore, ok := s.(namespace.Store)
	if !ok {
		t.Skip("store does not implement namespace.Store")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := newNamespace(namespace.Name("acme"))
	g := newGrant("grt-acme", principalSubject("admin"), access.RoleNamespaceAdmin, identity.NamespaceObject(ns.Name))
	// A nil differs is refused by the conditional append; this case proves the
	// creation transaction rolls back on append error.
	rec := audit.Conditional{Entry: lockEntry(ns.Name, at(10)), Differs: nil}

	d := newNamespaceDefault(ns.Name)
	grants := append([]access.Grant{g}, housekeepingNamespaceGrants(ns)...)
	initial := access.NamespaceGrants{Grants: grants, Default: d}
	err := rc.CreateNamespaceWithGrantsRecording(t.Context(), ns, initial, d.Entry, rec)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("err = %v, want audit.ErrInvalidEntry", err)
	}
	if _, getErr := nsStore.GetNamespace(t.Context(), ns.Name); !errors.Is(getErr, namespace.ErrNotFound) {
		t.Fatalf("GetNamespace err = %v, want namespace.ErrNotFound", getErr)
	}
	for i := range grants {
		if _, grantErr := s.GetGrant(t.Context(), grants[i].ID); !errors.Is(grantErr, access.ErrNotFound) {
			t.Fatalf("grant %s after rollback: %v", grants[i].ID, grantErr)
		}
	}
	wantNoNamespaceDefault(t, s, ns.Name)
	listing, listErr := aud.List(t.Context(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if listErr != nil {
		t.Fatalf("List: %v", listErr)
	}
	if len(listing.Entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(listing.Entries))
	}
}

func testCreateNamespaceWithGrantRecordingDiffersFalse(t *testing.T, s access.Store) {
	t.Helper()

	rc, ok := s.(access.RecordingCreator)
	if !ok {
		t.Skip("store does not implement access.RecordingCreator")
	}
	nsStore, ok := s.(namespace.Store)
	if !ok {
		t.Skip("store does not implement namespace.Store")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := newNamespace(namespace.Name("acme"))
	g := newGrant("grt-acme", principalSubject("admin"), access.RoleNamespaceAdmin, identity.NamespaceObject(ns.Name))
	rec := audit.Conditional{Entry: lockEntry(ns.Name, at(10)), Differs: differNever}

	initial := access.NamespaceGrants{Grants: []access.Grant{g}, Default: nil}
	if err := rc.CreateNamespaceWithGrantsRecording(t.Context(), ns, initial, entry(), rec); err != nil {
		t.Fatalf("CreateNamespaceWithGrantsRecording: %v", err)
	}
	if _, err := nsStore.GetNamespace(context.Background(), ns.Name); err != nil {
		t.Fatalf("GetNamespace: %v", err)
	}
	listing, err := aud.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if hasLockEntry(listing.Entries) {
		t.Fatalf("unexpected conditional entry appended: %+v", listing.Entries)
	}
}

func testCreateNamespaceWithGrantRecordingNameTaken(t *testing.T, s access.Store) {
	t.Helper()

	rc, ok := s.(access.RecordingCreator)
	if !ok {
		t.Skip("store does not implement access.RecordingCreator")
	}
	nsStore, ok := s.(namespace.Store)
	if !ok {
		t.Skip("store does not implement namespace.Store")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := newNamespace(namespace.Name("acme"))
	if err := nsStore.CreateNamespace(context.Background(), ns); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	ns2 := newNamespace(namespace.Name("acme"))
	g := newGrant("grt-acme2", principalSubject("admin"), access.RoleNamespaceAdmin, identity.NamespaceObject(ns2.Name))
	rec := audit.Conditional{Entry: lockEntry(ns2.Name, at(10)), Differs: differAlways}

	err := rc.CreateNamespaceWithGrantsRecording(
		context.Background(),
		ns2,
		access.NamespaceGrants{Grants: []access.Grant{g}, Default: nil},
		entry(),
		rec,
	)
	if !errors.Is(err, namespace.ErrAlreadyExists) {
		t.Fatalf("err = %v, want namespace.ErrAlreadyExists", err)
	}
	listing, listErr := aud.List(context.Background(), ns2.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if listErr != nil {
		t.Fatalf("List: %v", listErr)
	}
	if hasLockEntry(listing.Entries) {
		t.Fatalf("conditional entry appended on name conflict: %+v", listing.Entries)
	}
}

func testCreateNamespaceWithGrantRecordingConcurrentSameName(t *testing.T, s access.Store) {
	t.Helper()

	rc, ok := s.(access.RecordingCreator)
	if !ok {
		t.Skip("store does not implement access.RecordingCreator")
	}
	nsStore, ok := s.(namespace.Store)
	if !ok {
		t.Skip("store does not implement namespace.Store")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	counts := runConcurrentRecordingCreates(t, rc)
	if counts.ok != 1 || counts.exists != 1 {
		t.Fatalf("ok=%d exists=%d, want 1,1", counts.ok, counts.exists)
	}

	if _, err := nsStore.GetNamespace(context.Background(), namespace.Name("acme")); err != nil {
		t.Fatalf("GetNamespace: %v", err)
	}
	listing, err := aud.List(
		context.Background(),
		namespace.Name("acme"),
		audit.Page{Size: audit.DefaultPageSize, Before: 0},
	)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !hasLockEntry(listing.Entries) {
		t.Fatalf("conditional entry missing: %+v", listing.Entries)
	}
}

type recordingCounts struct {
	ok     int
	exists int
}

func runConcurrentRecordingCreates(t *testing.T, rc access.RecordingCreator) recordingCounts {
	t.Helper()

	type result struct{ err error }
	results := make(chan result, 2)
	var ready, start sync.WaitGroup
	ready.Add(2)
	start.Add(1)
	for i := range 2 {
		go func() {
			ready.Done()
			start.Wait()
			ns := newNamespace(namespace.Name("acme"))
			suffix := strconv.Itoa(i)
			g := newGrant(
				"grt-acme-"+suffix,
				principalSubject("admin"),
				access.RoleNamespaceAdmin,
				identity.NamespaceObject(ns.Name),
			)
			rec := audit.Conditional{Entry: lockEntry(ns.Name, at(10)), Differs: differAlways}
			e := entry()
			e.RequestID = "req-" + suffix
			results <- result{err: rc.CreateNamespaceWithGrantsRecording(context.Background(), ns, access.NamespaceGrants{Grants: []access.Grant{g}, Default: nil}, e, rec)}
		}()
	}
	ready.Wait()
	start.Done()

	var counts recordingCounts
	for range 2 {
		r := <-results
		if r.err == nil {
			counts.ok++
			continue
		}
		if errors.Is(r.err, namespace.ErrAlreadyExists) {
			counts.exists++
			continue
		}
		t.Fatalf("unexpected err: %v", r.err)
	}
	return counts
}

func differAlways(_ audit.Entry, _ bool) bool { return true }
func differNever(_ audit.Entry, _ bool) bool  { return false }

// testCreateNamespaceWithGrantRecordingEntryOfAnotherNamespace is the hostile
// case of the namespace check: the conditional entry names the existing
// namespace beta, not the namespace that the call creates. The call is refused
// with audit.ErrInvalidEntry, and no namespace, grant or entry is stored.
func testCreateNamespaceWithGrantRecordingEntryOfAnotherNamespace(t *testing.T, s access.Store) {
	t.Helper()

	rc, ok := s.(access.RecordingCreator)
	if !ok {
		t.Skip("store does not implement access.RecordingCreator")
	}
	nsStore, ok := s.(namespace.Store)
	if !ok {
		t.Skip("store does not implement namespace.Store")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	beta := newNamespace(namespace.Name("beta"))
	if err := nsStore.CreateNamespace(context.Background(), beta); err != nil {
		t.Fatalf("CreateNamespace beta: %v", err)
	}

	ns := newNamespace(namespace.Name("acme"))
	g := newGrant("grt-acme", principalSubject("admin"), access.RoleNamespaceAdmin, identity.NamespaceObject(ns.Name))
	rec := audit.Conditional{Entry: lockEntry(beta.Name, at(10)), Differs: differAlways}

	err := rc.CreateNamespaceWithGrantsRecording(
		context.Background(),
		ns,
		access.NamespaceGrants{Grants: []access.Grant{g}, Default: nil},
		entry(),
		rec,
	)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("err = %v, want audit.ErrInvalidEntry", err)
	}
	if _, getErr := nsStore.GetNamespace(context.Background(), ns.Name); !errors.Is(getErr, namespace.ErrNotFound) {
		t.Fatalf("GetNamespace err = %v, want namespace.ErrNotFound", getErr)
	}
	if _, grantErr := s.GetGrant(context.Background(), g.ID); !errors.Is(grantErr, access.ErrNotFound) {
		t.Fatalf("GetGrant err = %v, want access.ErrNotFound", grantErr)
	}
	for _, name := range []namespace.Name{ns.Name, beta.Name} {
		listing, listErr := aud.List(context.Background(), name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
		if listErr != nil {
			t.Fatalf("List %s: %v", name, listErr)
		}
		if hasLockEntry(listing.Entries) {
			t.Fatalf("conditional entry stored in %s: %+v", name, listing.Entries)
		}
	}
}
