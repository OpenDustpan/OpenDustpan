package storetest

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/graph/unitfacts"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

type factStore interface {
	followerAccessStore
	namespaceReader
	unitfacts.Store
	objectcontext.Store
}

var errPrivateContext = errors.New("private context canary")

type factReads struct {
	unitfacts.Store

	refs        []objectcontext.Ref
	follower    graph.Unit
	fail, stale bool
}

func (r *factReads) ReviewUnits(
	ctx context.Context,
	refs []access.UnitRef,
) (map[access.UnitRef]access.UnitState, error) {
	rows, err := r.Store.ReviewUnits(ctx, refs)
	if err == nil && r.stale {
		ref := access.UnitRef{Namespace: r.follower.Namespace, ID: r.follower.ID}
		if row, ok := rows[ref]; ok {
			row.Object = row.Object.WithUnitID("replacement")
			rows[ref] = row
		}
	}
	return rows, err
}

func (r *factReads) Entries(ctx context.Context, refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
	r.refs = append(r.refs, refs...)
	for _, ref := range refs {
		if r.fail && ref == objectcontext.UnitRef(r.follower) {
			return nil, errPrivateContext
		}
	}
	return r.Store.Entries(ctx, refs)
}

func (r *factReads) checkRefs(t *testing.T, want ...objectcontext.Ref) {
	t.Helper()
	if !slices.Equal(r.refs, want) {
		t.Fatalf("owner lookups: got %v, want %v", r.refs, want)
	}
	r.refs = nil
}

type checkedFacts struct {
	reader   graph.UnitReader
	expected followerFacts
}

func (c checkedFacts) Describe(ctx context.Context, units []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	if _, err := c.expected.Describe(ctx, units); err != nil {
		return nil, err
	}
	return c.reader.Describe(ctx, units)
}

func testFollowerFacts(t *testing.T, store, other Store) {
	t.Helper()
	s, ok := store.(factStore)
	if !ok {
		t.Fatal("missing follower facts ports")
	}
	tr, placement := setupFollowerAccess(t, s)
	reader, grant := grantFollowerAccess(t, s, tr.Source, placement)
	source, follower := tr.Source, tr.Unit
	ctx := t.Context()
	ns, err := s.GetNamespace(ctx, source.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	put := func(ref objectcontext.Ref, owner string) {
		t.Helper()
		var patch objectcontext.Patch
		summary := "private summary canary"
		patch.Summary = &summary
		patch.Owners = &[]string{owner}
		_, e := s.SetAPI(
			ctx,
			ref,
			patch,
			"user:ada",
			ns.Fence(),
			lifecycleEntry(ns.Name, "unit:set-context"),
		)
		if e != nil {
			t.Fatal(e)
		}
	}
	col := placement.Collection.Name.String()
	put(objectcontext.NamespaceRef(ns.Name), "group:default")
	put(objectcontext.CollectionRef(ns.Name, col), "group:collection")
	facts := followerFacts{t: t, allowed: map[graph.Unit]graph.Facts{
		source:   {Name: "web/prod", Collection: "", Owners: []string{"group:default"}, Deleted: false},
		follower: {Name: "private-app", Collection: col, Owners: []string{"group:collection"}, Deleted: false},
	}}
	reads := &factReads{Store: s, refs: nil, follower: follower, fail: false, stale: false}
	sources := graph.Sources{
		Edges:  s,
		Access: reader,
		Units:  checkedFacts{reader: unitfacts.New(reads), expected: facts},
		Now:    now,
	}
	checkReadableFollower(t, sources, tr, facts)
	put(objectcontext.UnitRef(follower), "group:unit")
	facts.allowed[follower].Owners[0] = "group:unit"
	checkReadableFollower(t, sources, tr, facts)
	var empty graph.WalkResult
	reads.fail = true
	failed, err := graph.Dependents(ctx, sources, source)
	if !errors.Is(err, unitfacts.ErrRead) || err.Error() != "describe units: cannot read graph unit facts" ||
		!reflect.DeepEqual(failed, empty) {
		t.Fatalf("context failure: %+v, %v", failed, err)
	}
	reads.fail = false
	checkReadableFollower(t, sources, tr, facts)
	reads.stale = true
	checkDependents(t, sources, tr, 0, 0)
	reads.stale = false
	reads.refs = nil
	checkReadableFollower(t, sources, tr, facts)
	parent := objectcontext.NamespaceRef(ns.Name)
	reads.checkRefs(t, objectcontext.UnitRef(source), parent,
		objectcontext.UnitRef(follower), objectcontext.CollectionRef(ns.Name, col), parent)
	revokeFollowerGrant(t, other, grant)
	visible := sources.Units
	onlySource := followerFacts{t: t, allowed: map[graph.Unit]graph.Facts{source: facts.allowed[source]}}
	sources.Units = checkedFacts{reader: unitfacts.New(reads), expected: onlySource}
	checkDependents(t, sources, tr, 0, 1)
	reads.checkRefs(t, objectcontext.UnitRef(source), parent)
	denied, err := graph.Dependents(ctx, sources, follower)
	if !errors.Is(err, graph.ErrNotFound) || err.Error() != graph.ErrNotFound.Error() ||
		!reflect.DeepEqual(denied, empty) {
		t.Fatalf("denied: %+v, %v", denied, err)
	}
	reads.checkRefs(t)

	checkDeletedSource(t, s, ns, sources, source)
	sources.Units = visible
	want := facts.allowed[source]
	want.Deleted = true
	result, err := graph.Dependents(ctx, sources, source)
	if err != nil || !reflect.DeepEqual(result.Start, graph.Node{Unit: source, Facts: want, Hops: 0}) {
		t.Fatalf("deleted source: %+v, %v", result, err)
	}
}

func checkDeletedSource(t *testing.T, s factStore, ns namespace.Namespace, sources graph.Sources, source graph.Unit) {
	t.Helper()
	ctx := t.Context()
	replacement := newStack(ns.Name, "web", "prod")
	d := inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()}
	if err := s.ForceDeleteStack(ctx, replacement.Ref, ns.Fence(), d); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateStack(ctx, replacement, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	var empty graph.WalkResult
	source.ID = replacement.ID.String()
	denied, err := graph.Dependents(ctx, sources, source)
	if !errors.Is(err, graph.ErrNotFound) || err.Error() != graph.ErrNotFound.Error() ||
		!reflect.DeepEqual(denied, empty) {
		t.Fatalf("replacement: %+v, %v", denied, err)
	}

	grant := unitGrant("grt-namespace", identity.NamespaceObject(ns.Name))
	fence, entry := GrantWrite(t, s, grant.Object, now(), "grant:"+grant.ID)
	if err = s.CreateGrant(ctx, grant, fence, entry, nil); err != nil {
		t.Fatal(err)
	}
}
