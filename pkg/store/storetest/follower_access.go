package storetest

import (
	"context"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/internal/graphaccess"
	"opendustpan.org/opendustpan/internal/placementtest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type followerAccessStore interface {
	followerStore
	workspace.PlacedStore
	collection.Store
	access.Store
	access.Callers
	access.Units
	access.ReviewStore
	principal.Store
}

func followerReader(t *testing.T, s followerAccessStore, caller identity.Principal) graphaccess.Reader {
	t.Helper()
	collections, err := collection.NewService(collection.Config{Store: s, Namespaces: s, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store: s, Callers: s, Collections: collections, Units: s, Principals: s, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return graphaccess.New(graphaccess.Ports{
		Authorizer: authz, Collections: collections, Store: s, Audit: s, Now: now,
	}, caller)
}

// Only the facts are synthetic. Fail even if the walk discards a hidden lookup.
type followerFacts struct {
	t       *testing.T
	allowed map[graph.Unit]graph.Facts
}

func (f followerFacts) Describe(_ context.Context, units []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	f.t.Helper()
	out := make(map[graph.Unit]graph.Facts)
	for _, u := range units {
		facts, ok := f.allowed[u]
		if !ok {
			f.t.Fatal("read facts of a hidden unit")
		}
		out[u] = facts
	}
	return out, nil
}

func grantFollowerAccess(
	t *testing.T, s followerAccessStore, source graph.Unit, placement workspace.Placement,
) (graphaccess.Reader, access.Grant) {
	t.Helper()
	ctx := t.Context()
	obj, err := identity.UnitObject(source.Tool, source.Namespace, "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	col := identity.CollectionObject(source.Namespace, placement.Collection.Name.String()).
		WithCollectionID(placement.CollectionID)
	grant := unitGrant("grt-follower", col)
	p := coverNamespacePrincipal(grant.Subject.ID, "graph-reader", "")
	if err = s.CreatePrincipal(ctx, p, ServerChange(now(), principal.Ref(p.ID))); err != nil {
		t.Fatal(err)
	}
	grants := []access.Grant{unitGrant("grt-source", obj.WithUnitID(source.ID)), grant}
	for i := range grants {
		g := &grants[i]
		fence, e := GrantWrite(t, s, g.Object, now(), "grant:"+g.ID)
		if err = s.CreateGrant(ctx, *g, fence, e, nil); err != nil {
			t.Fatal(err)
		}
	}

	return followerReader(t, s, signedIn(p)), grant
}

func setupFollowerAccess(
	t *testing.T,
	s followerAccessStore,
) (trigger.Trigger, workspace.Placement) {
	t.Helper()
	ctx := t.Context()
	ns := newNamespace(t, s, "acme")
	a := newStack(ns.Name, "web", "prod")
	if err := s.CreateStack(ctx, a, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	b := newTestWorkspace(ns, mustWorkspaceName(t, "private-app"))
	placement := placementtest.Workspace(t, s, ns.Fence())
	if err := s.CreateWorkspacePlaced(ctx, b, placement, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	source := graph.Unit{Namespace: ns.Name, Tool: "pulumi", ID: a.ID.String()}
	follower := graph.Unit{Namespace: ns.Name, Tool: "opentofu", ID: b.ID.String()}
	tr := declaredFollower(source, follower)
	entry := deleteEntry(ns.Name)
	entry.At, entry.Action = now(), "trigger:put"
	if err := s.Triggers().Put(ctx, tr, ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}

	return tr, placement
}

func testFollowerGrantRemoval(t *testing.T, store, other Store) {
	t.Helper()
	s, ok := store.(followerAccessStore)
	if !ok {
		t.Fatal("missing follower access ports")
	}
	tr, placement := setupFollowerAccess(t, s)
	reader, grant := grantFollowerAccess(t, s, tr.Source, placement)
	source, follower := tr.Source, tr.Unit
	ctx := t.Context()
	facts := followerFacts{t: t, allowed: map[graph.Unit]graph.Facts{
		source: {Name: "web/prod", Collection: "", Owners: nil, Deleted: false},
		follower: {
			Name:       "private-app",
			Collection: placement.Collection.Name.String(),
			Owners:     []string{"private-owner"},
			Deleted:    false,
		},
	}}
	sources := graph.Sources{Edges: s, Access: reader, Units: facts, Now: now}
	checkReadableFollower(t, sources, tr, facts)

	start := graph.Node{Unit: source, Facts: facts.allowed[source], Hops: 0}
	complete := graph.Completeness{Since: now().Add(-graph.DefaultWindow), Hidden: 1, Truncated: false}
	revokeFollowerGrant(t, other, grant)
	delete(facts.allowed, follower)
	after, err := graph.Dependents(ctx, sources, source)
	if err != nil || !reflect.DeepEqual(after.Start, start) || len(after.Nodes) != 0 || len(after.Edges) != 0 ||
		after.Complete != complete {
		t.Fatalf("after grant removal: %+v, %v", after, err)
	}
}

func revokeFollowerGrant(t *testing.T, s Store, grant access.Grant) {
	t.Helper()
	grants, ok := s.(access.GrantStore)
	if !ok {
		t.Fatal("missing grant store on the second handle")
	}
	fence, e := GrantWrite(t, s, grant.Object, now(), "grant:"+grant.ID)
	if err := grants.RevokeGrant(t.Context(), grant.ID, fence, e, nil); err != nil {
		t.Fatal(err)
	}
}

func checkReadableFollower(t *testing.T, sources graph.Sources, tr trigger.Trigger, facts followerFacts) {
	t.Helper()
	source, follower := tr.Source, tr.Unit
	before, err := graph.Dependents(t.Context(), sources, source)
	start := graph.Node{Unit: source, Facts: facts.allowed[source], Hops: 0}
	node := graph.Node{Unit: follower, Facts: facts.allowed[follower], Hops: 1}
	complete := graph.Completeness{Since: now().Add(-graph.DefaultWindow), Hidden: 0, Truncated: false}
	edge, declared := tr.DeclaredEdge(now())
	if err != nil || !declared || !reflect.DeepEqual(before, graph.WalkResult{
		Start: start, Nodes: []graph.Node{node}, Edges: []graph.Edge{edge}, Complete: complete,
	}) {
		t.Fatalf("before grant removal: %+v, %v", before, err)
	}
}
