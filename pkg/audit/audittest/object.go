package audittest

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The two objects of the cases.
const (
	objectA = "cho-a"
	objectB = "cho-b"
)

// appendObject appends an entry of the object objectID to ns.
func appendObject(t *testing.T, s Store, ns namespace.Namespace, subject, objectID string) {
	t.Helper()

	e := newEntry(ns.Name, subject, "req-"+subject, now())
	e.ObjectID = objectID

	appendEntry(t, s, ns.Fence(), e)
}

// listObject reads one page of an object and fails the test on an error.
func listObject(t *testing.T, s Store, scope namespace.Name, objectID string, page audit.Page) audit.Listing {
	t.Helper()

	listing, err := s.ListObject(t.Context(), scope, objectID, page)
	if err != nil {
		t.Fatalf("list object %s of %s with %+v: %v", objectID, scope, page, err)
	}

	return listing
}

// testListObject proves that the list of an object holds its entries only,
// newest first and with every field, and that an object with no entries reads
// as an empty listing.
func testListObject(t *testing.T, ts TestStore) {
	t.Helper()

	s := ts.Store
	ns := newNamespace(t, s)

	appendObject(t, s, ns, "a-1", objectA)
	appendObject(t, s, ns, "b-1", objectB)
	appendObject(t, s, ns, "a-2", objectA)
	appendObject(t, s, ns, "none", "")

	page := audit.Page{Size: audit.DefaultPageSize, Before: 0}

	got := listObject(t, s, ns.Name, objectA, page)
	checkSubjects(t, got.Entries, "a-2", "a-1")

	if got.More {
		t.Fatal("More = true on the only page, want false")
	}

	for i := range got.Entries {
		e := got.Entries[i]
		if hash := audit.ComputeHash(e, e.PrevHash); hash != e.Hash {
			t.Fatalf("entry %d has hash %q, want %q", e.Sequence, e.Hash, hash)
		}
	}

	checkSubjects(t, listObject(t, s, ns.Name, "cho-unknown", page).Entries)
}

// testListObjectIsolation proves that the list of an object of one namespace
// holds no entry of the same object ID in another namespace.
func testListObjectIsolation(t *testing.T, ts TestStore) {
	t.Helper()

	s := ts.Store
	ns := newNamespace(t, s)

	other := ns
	other.ID = namespace.NewID()
	other.Name = "other"

	if err := s.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("create namespace %q: %v", other.Name, err)
	}

	appendObject(t, s, ns, "own", objectA)
	appendObject(t, s, other, "foreign", objectA)

	page := audit.Page{Size: audit.DefaultPageSize, Before: 0}

	checkSubjects(t, listObject(t, s, ns.Name, objectA, page).Entries, "own")
	checkSubjects(t, listObject(t, s, other.Name, objectA, page).Entries, "foreign")
	checkSubjects(t, listObject(t, s, audit.ServerScope, objectA, page).Entries)
}

// testListObjectServerScope proves that ServerScope reads as a scope.
func testListObjectServerScope(t *testing.T, ts TestStore) {
	t.Helper()

	e := newServerEntry("server", "req-server")
	e.ObjectID = objectA

	if _, err := ts.Store.AppendServer(t.Context(), e); err != nil {
		t.Fatalf("append server entry: %v", err)
	}

	page := audit.Page{Size: audit.DefaultPageSize, Before: 0}

	checkSubjects(t, listObject(t, ts.Store, audit.ServerScope, objectA, page).Entries, "server")
}

// testListObjectPages proves that the sequence of the last entry of a page
// starts the next page, and that More counts the entries of the object only.
func testListObjectPages(t *testing.T, ts TestStore) {
	t.Helper()

	s := ts.Store
	ns := newNamespace(t, s)

	for i := 1; i <= 4; i++ {
		appendObject(t, s, ns, fmt.Sprintf("b-%d", i), objectB)
		appendObject(t, s, ns, fmt.Sprintf("a-%d", i), objectA)
	}

	first := listObject(t, s, ns.Name, objectA, audit.Page{Size: 2, Before: 0})
	checkSubjects(t, first.Entries, "a-4", "a-3")

	if !first.More {
		t.Fatal("first page More = false, want true")
	}

	last := listObject(t, s, ns.Name, objectA, audit.Page{Size: 2, Before: first.Entries[1].Sequence})
	checkSubjects(t, last.Entries, "a-2", "a-1")

	if last.More {
		t.Fatal("last page More = true, want false: the entries below are of another object")
	}
}

// testListObjectHostileIDs sends each hostile object ID straight to the
// adapter, as if the handler had failed to stop it. An entry with the same
// object ID exists, so a store without the check reads it.
func testListObjectHostileIDs(t *testing.T, ts TestStore) {
	t.Helper()

	s := ts.Store
	ns := newNamespace(t, s)

	for i, tc := range []struct{ name, id string }{
		{name: "empty", id: ""},
		{name: "a space", id: "cho a"},
		{name: "SQL text", id: "x' OR '1'='1"},
		{name: "a comment and a union", id: "a' UNION SELECT hash FROM audit_entries --"},
		{name: "a path", id: "../cho-a"},
		{name: "a wildcard", id: "cho-%"},
		{name: "a letter that is not ASCII", id: "cho-\u00e9"},
		{name: "over-long", id: strings.Repeat("a", audit.MaxObjectIDLen+1)},
	} {
		appendObject(t, s, ns, fmt.Sprintf("hostile-%d", i), tc.id)

		t.Run(tc.name, func(t *testing.T) {
			listing, err := s.ListObject(t.Context(), ns.Name, tc.id, audit.Page{Size: 0, Before: 0})
			if !errors.Is(err, audit.ErrInvalidFilter) || len(listing.Entries) != 0 {
				t.Fatalf("ListObject(%q) = %d entries, %v; want no entry and %v",
					tc.id, len(listing.Entries), err, audit.ErrInvalidFilter)
			}
		})
	}

	longest := strings.Repeat("a", audit.MaxObjectIDLen)
	appendObject(t, s, ns, "longest", longest)
	checkSubjects(t, listObject(t, s, ns.Name, longest, audit.Page{Size: 0, Before: 0}).Entries, "longest")
}

// testListObjectHostilePages sends each page that Normalized refuses straight
// to the adapter.
func testListObjectHostilePages(t *testing.T, ts TestStore) {
	t.Helper()

	s := ts.Store
	ns := newNamespace(t, s)
	appendObject(t, s, ns, "a-1", objectA)

	for _, page := range []audit.Page{
		{Size: 0, Before: -1},
		{Size: 0, Before: math.MinInt64},
		{Size: -1, Before: 0},
		{Size: audit.MaxPageSize + 1, Before: 0},
		{Size: math.MaxInt, Before: 0},
	} {
		listing, err := s.ListObject(t.Context(), ns.Name, objectA, page)
		if !errors.Is(err, audit.ErrInvalidPage) || len(listing.Entries) != 0 {
			t.Fatalf("ListObject(%+v) = %d entries, %v; want no entry and %v",
				page, len(listing.Entries), err, audit.ErrInvalidPage)
		}
	}
}

// testObjectIDTooLong proves that a store keeps an object ID of the longest
// length, and refuses a longer one with audit.ErrInvalidEntry and no driver
// error, in a namespace and in ServerScope.
func testObjectIDTooLong(t *testing.T, ts TestStore) {
	t.Helper()

	s := ts.Store
	ns := newNamespace(t, s)

	appendObject(t, s, ns, "longest", strings.Repeat("a", audit.MaxEntryObjectIDLen))

	before := serverEntryCount(t, s)

	for _, size := range []int{audit.MaxEntryObjectIDLen + 1, 4000} {
		e := newEntry(ns.Name, "refused", "req-refused", now())
		e.ObjectID = strings.Repeat("b", size)

		if _, err := s.Append(t.Context(), ns.Fence(), e); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Fatalf("append an object ID of %d bytes: err = %v, want %v", size, err, audit.ErrInvalidEntry)
		}

		server := newServerEntry("refused", "req-refused")
		server.ObjectID = e.ObjectID

		if _, err := s.AppendServer(t.Context(), server); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Fatalf("append to the server scope an object ID of %d bytes: err = %v, want %v",
				size, err, audit.ErrInvalidEntry)
		}
	}

	checkSubjects(t, listPage(t, s, ns.Name, audit.Page{Size: 0, Before: 0}).Entries, "longest")

	if got := serverEntryCount(t, s); got != before {
		t.Fatalf("the server scope holds %d entries, want %d", got, before)
	}
}
