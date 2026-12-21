package storetest

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/graph/owners"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/objectcontext"
	"opendustpan.org/opendustpan/pkg/objectcontext/objectcontexttest"
)

// CheckContextQueries counts the SQL statements of each Entries call.
func CheckContextQueries(ctx context.Context, t *testing.T, h objectcontexttest.Harness, statements *[]string) {
	t.Helper()
	a, b := objectcontext.NamespaceRef("acme"), objectcontext.NamespaceRef("beta")
	missing := objectcontext.NamespaceRef("absent")
	col := objectcontext.CollectionRef("acme", "absent")
	first, second := seedContext(ctx, t, h, a), seedContext(ctx, t, h, b)
	h.Collection(t, "acme", "web")
	web := objectcontext.CollectionRef("acme", "web")

	for _, tc := range []struct {
		name string
		refs []objectcontext.Ref
		want []objectcontext.Entry
	}{
		{"repeated", []objectcontext.Ref{a, col, col, a}, []objectcontext.Entry{first, first}},
		{"collection", []objectcontext.Ref{web, a, web}, []objectcontext.Entry{first}},
		{"missing", []objectcontext.Ref{missing, missing}, nil},
		{"mixed", []objectcontext.Ref{a, missing, b, a, missing}, []objectcontext.Entry{first, second, first}},
	} {
		*statements = nil
		got, err := h.Store.Entries(ctx, tc.refs)
		if err != nil {
			t.Fatalf("%s: Entries: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Entries did not return the expected entries in order", tc.name)
		}
		checkContextBatchSQL(t, *statements)
	}
	*statements = nil
	bad := a
	bad.Name = "extra"
	got, err := h.Store.Entries(ctx, []objectcontext.Ref{a, bad})
	if !errors.Is(err, objectcontext.ErrInvalidObject) || got != nil || len(*statements) != 0 {
		t.Errorf("invalid batch: got %d entries and %d statements, error %v", len(got), len(*statements), err)
	}
}

func checkContextBatchSQL(t *testing.T, statements []string) {
	t.Helper()
	sql := strings.Join(statements, " ")
	if strings.Count(sql, "-- name: ") != 1 || !strings.Contains(sql, "-- name: ListObjectContextBatch ") {
		t.Errorf("want one context batch query, got %d named queries", strings.Count(sql, "-- name: "))
	}
}

func seedContext(
	ctx context.Context,
	t *testing.T,
	h objectcontexttest.Harness,
	ref objectcontext.Ref,
) objectcontext.Entry {
	t.Helper()
	fence := h.Namespace(t, ref.Namespace.String())
	return seedContextEntry(ctx, t, h, ref, fence)
}

func seedContextEntry(
	ctx context.Context,
	t *testing.T,
	h objectcontexttest.Harness,
	ref objectcontext.Ref,
	fence namespace.Fence,
) objectcontext.Entry {
	t.Helper()
	p := objectcontext.Patch{Summary: new(ref.Namespace.String()), Runbook: nil, OnCall: nil, Owners: nil, Links: nil}
	const timestamp = 1_800_000_000_000
	e := audit.Entry{
		At: time.UnixMilli(timestamp).UTC(), Namespace: ref.Namespace, Subject: "user:ada", IDPSubject: "",
		TokenID: "", Action: "unit:set-context", Object: ref.Key(), Version: "", ValuePath: "",
		ValueCount: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", PrevHash: "", Hash: "", Sequence: 0, Changes: nil,
		ObjectID: "", FenceVersion: 0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
	got, err := h.Store.SetAPI(ctx, ref, p, "user:ada", fence, e)
	if err != nil {
		t.Fatalf("SetAPI: %v", err)
	}
	return got
}

// CheckContextLookupScope sends hostile sequences to Entries: a namespace
// result of one read must not answer for another namespace, a later read or a
// concurrent caller.
func CheckContextLookupScope(ctx context.Context, t *testing.T, h objectcontexttest.Harness) {
	t.Helper()
	a, b := objectcontext.NamespaceRef("acme"), objectcontext.NamespaceRef("beta")
	late := objectcontext.NamespaceRef("late")
	first, second := seedContext(ctx, t, h, a), seedContext(ctx, t, h, b)

	// A miss for one namespace and a hit for another stay apart in one read.
	got, err := h.Store.Entries(ctx, []objectcontext.Ref{late, a, late, b, a})
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if want := []objectcontext.Entry{first, second, first}; !reflect.DeepEqual(got, want) {
		t.Errorf("one read: got %d entries %v, want acme, beta, acme", len(got), got)
	}

	// A miss in one read does not answer for a later read.
	third := seedContext(ctx, t, h, late)
	got, err = h.Store.Entries(ctx, []objectcontext.Ref{late, a})
	if err != nil {
		t.Fatalf("Entries after create: %v", err)
	}
	if want := []objectcontext.Entry{third, first}; !reflect.DeepEqual(got, want) {
		t.Errorf("later read: got %d entries %v, want late, acme", len(got), got)
	}

	checkConcurrentContextReads(ctx, t, h.Store, []contextCase{{a, first}, {b, second}})
}

// contextCase is a reference and the one entry that a read of it returns.
type contextCase struct {
	ref  objectcontext.Ref
	want objectcontext.Entry
}

// checkConcurrentContextReads runs Entries from concurrent callers. Each
// caller must see only the entry of its own namespace.
func checkConcurrentContextReads(ctx context.Context, t *testing.T, s objectcontext.Store, cases []contextCase) {
	t.Helper()
	var wg sync.WaitGroup
	for i := range cases {
		for range 4 {
			wg.Go(func() { readContextRepeatedly(ctx, t, s, &cases[i]) })
		}
	}
	wg.Wait()
}

// readContextRepeatedly reads c.ref ten times and reports the first read that
// returns another entry.
func readContextRepeatedly(ctx context.Context, t *testing.T, s objectcontext.Store, c *contextCase) {
	t.Helper()
	want := []objectcontext.Entry{c.want, c.want}
	for range 10 {
		got, err := s.Entries(ctx, []objectcontext.Ref{c.ref, c.ref})
		if err != nil {
			t.Errorf("concurrent read of %s: Entries: %v", c.ref.Namespace, err)
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("concurrent read of %s: got %v, want two entries of its namespace", c.ref.Namespace, got)
			return
		}
	}
}

// CheckGraphOwners reads the owners of a stored state version.
func CheckGraphOwners(t *testing.T, h objectcontexttest.Harness) {
	t.Helper()

	unit := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-1"}
	// A unit in another namespace holds other owners. Read must not mix
	// the owners of the two namespaces.
	other := graph.Unit{Namespace: "other", Tool: "opentofu", ID: "ws-2"}
	storeGraphOwners(t, h, unit, "group:net")
	storeGraphOwners(t, h, other, "group:other")

	chainOf := func(u graph.Unit) []objectcontext.Ref {
		return []objectcontext.Ref{objectcontext.UnitRef(u), objectcontext.NamespaceRef(u.Namespace)}
	}
	got, err := owners.Read(t.Context(), h.Store, map[graph.Unit][]objectcontext.Ref{unit: chainOf(unit)})
	if err != nil || !reflect.DeepEqual(got, map[graph.Unit][]string{unit: {"group:net"}}) {
		t.Fatalf("Read = %v, %v", got, err)
	}

	both := map[graph.Unit][]objectcontext.Ref{unit: chainOf(unit), other: chainOf(other)}
	got, err = owners.Read(t.Context(), h.Store, both)
	want := map[graph.Unit][]string{unit: {"group:net"}, other: {"group:other"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Read of both namespaces = %v, %v", got, err)
	}
}

// storeGraphOwners stores a state version output of unit with one owner.
func storeGraphOwners(t *testing.T, h objectcontexttest.Harness, unit graph.Unit, owner string) {
	t.Helper()

	fence := h.Namespace(t, string(unit.Namespace))
	h.Unit(t, unit)
	var output objectcontext.Output
	output.SchemaVersion = 1
	output.Owners = []string{owner}
	item := objectcontext.OutputItem{ID: "sv-1", Seq: 1}
	const timestamp = 1_800_000_000
	entries := output.Entries(unit, "", item.ID, time.Unix(timestamp, 0).UTC())
	if err := h.Store.ReplaceOutput(t.Context(), objectcontext.UnitRef(unit), item, entries, fence); err != nil {
		t.Fatalf("ReplaceOutput: %v", err)
	}
}
