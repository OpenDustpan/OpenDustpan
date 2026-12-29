package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

type followerStore interface {
	Store
	WorkspaceStore
	auditLister
	graph.EdgeReader
	Triggers() trigger.Store
}

type visibleUnits map[graph.Unit]bool

func (v visibleUnits) Readable(context.Context, []graph.Unit) (map[graph.Unit]bool, error) {
	return v, nil
}

func (v visibleUnits) Describe(_ context.Context, units []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	facts := make(map[graph.Unit]graph.Facts)
	for _, u := range units {
		facts[u] = graph.Facts{Name: u.ID, Collection: "", Owners: nil, Deleted: false}
	}
	return facts, nil
}

func declaredFollower(source, follower graph.Unit) trigger.Trigger {
	return trigger.Trigger{
		ID:      "follow",
		Kind:    trigger.KindFollows,
		Unit:    follower,
		Source:  source,
		Enabled: true,
		Frequency: trigger.Frequency{
			Preset: "",
			Cron:   "",
		},
		LastSaver:   "alice",
		RunAsID:     "",
		Paths:       trigger.StoredPaths(""),
		LastSaverID: "prn-alice",
	}
}

func testDeclaredFollowers(t *testing.T, store Store) {
	t.Helper()
	s, ok := store.(followerStore)
	if !ok {
		t.Fatal("missing follower edge reader")
	}
	ctx := t.Context()
	ns := newNamespace(t, s, "acme")
	a := newStack(ns.Name, "web", "prod")
	if err := s.CreateStack(ctx, a, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	b := createTestWorkspace(t, s, ns, "app")
	c := createTestWorkspace(t, s, ns, "net")
	source := graph.Unit{Namespace: ns.Name, Tool: "pulumi", ID: a.ID.String()}
	follower := graph.Unit{Namespace: ns.Name, Tool: "opentofu", ID: b.ID.String()}
	other := graph.Unit{Namespace: ns.Name, Tool: "opentofu", ID: c.ID.String()}
	tr := declaredFollower(source, follower)
	entry := deleteEntry(ns.Name)
	entry.Action = "trigger:put"
	put := func() {
		t.Helper()
		if err := s.Triggers().Put(ctx, tr, ns.Fence(), entry); err != nil {
			t.Fatal(err)
		}
	}
	visible := visibleUnits{source: true, follower: true, other: true}
	sources := graph.Sources{
		Edges:  s,
		Units:  visible,
		Access: visible,
		Now:    func() time.Time { return now().Add(2 * graph.DefaultWindow) },
	}
	original := tr
	check := func(n, hidden int) { t.Helper(); checkDependents(t, sources, original, n, hidden) }
	checkInvalidFollowers(t, s, ns, tr)
	checkStaleFollowerDelete(t, s, ns, a)
	checkForeignDeleteFence(t, s, a.Ref, c.Ref)
	tr.Source.ID = "missing"
	if putErr := s.Triggers().Put(ctx, tr, ns.Fence(), entry); !errors.Is(putErr, trigger.ErrUnitGone) {
		t.Fatalf("missing source: put = %v, want ErrUnitGone", putErr)
	}
	upstream, err := s.Edges(ctx, []graph.Unit{follower}, graph.Upstream, now(), 1)
	if err != nil || len(upstream) != 0 {
		t.Fatalf("missing source: %v, %v", upstream, err)
	}
	tr.Source = source
	put()
	check(1, 0)
	visible[follower] = false
	check(0, 1)
	d := inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()}
	refuse := func() {
		t.Helper()
		checkBlockedStack(t, s, a, ns.Fence(), d)
	}
	refuse()
	visible[follower] = true
	tr.Enabled = false
	put()
	check(1, 0)
	refuse()
	tr.Source = other
	put()
	check(0, 0)
	checkWorkspaceFollower(t, s, ns, c, tr)
	tr.Source = source
	put()
	entry.Action = "trigger:delete"
	if err := s.Triggers().Delete(ctx, ns.Name, tr.ID, ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}
	check(0, 0)
	entry.Action = "trigger:put"
	put()
	tr.ID = "duplicate"
	put()
	check(1, 0)
	refuse()
	checkFollowerScope(t, s, source)
	tr.Enabled = true
	put()
	if err := s.ForceDeleteStack(ctx, a.Ref, ns.Fence(), d); err != nil {
		t.Fatal(err)
	}
	check(1, 0)
	checkFollowerAudit(t, s, source)
	checkReplacementStack(t, s, ns, tr)
}

func checkBlockedStack(t *testing.T, s followerStore, a stack.Stack, fence namespace.Fence, d inventory.Deletion) {
	t.Helper()
	before := lastFollowerSequence(t, s, a.Ref.Namespace)
	deleteErr := s.DeleteStack(t.Context(), a.Ref, fence, stack.EmptyGuard(), d)
	if lastFollowerSequence(t, s, a.Ref.Namespace) != before {
		t.Fatal("refusal committed a change entry")
	}
	if !errors.Is(deleteErr, dependency.ErrHasDependents) {
		t.Fatalf("delete: %v", deleteErr)
	}
}

func checkForeignDeleteFence(t *testing.T, s followerStore, st stack.Ref, ws workspace.Ref) {
	t.Helper()
	foreign := newNamespace(t, s, "elsewhere")
	fence := foreign.Fence()
	d := inventory.Deletion{Entry: deleteEntry(foreign.Name), PurgeAfter: purgeAt()}
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		remove func() error
	}{
		{"stack", func() error { return s.DeleteStack(ctx, st, fence, stack.EmptyGuard(), d) }},
		{"forced stack", func() error { return s.ForceDeleteStack(ctx, st, fence, d) }},
		{"workspace", func() error { return workspacetest.ForceDelete(ctx, s, ws, fence, d) }},
	} {
		if err := tc.remove(); !errors.Is(err, namespace.ErrFenced) {
			t.Errorf("%s accepted a fence for another namespace", tc.name)
		}
	}
	page, err := s.List(ctx, foreign.Name, audit.Page{Size: 1, Before: 0})
	if err != nil || len(page.Entries) != 0 {
		t.Fatal("delete wrote to the other namespace")
	}
}

func checkStaleFollowerDelete(t *testing.T, s followerStore, ns namespace.Namespace, a stack.Stack) {
	t.Helper()
	stale := ns.Fence()
	stale.FailoverVersion++
	d := inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()}
	err := s.DeleteStack(t.Context(), a.Ref, stale, stack.EmptyGuard(), d)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("stale delete: %v", err)
	}
	err = s.ForceDeleteStack(t.Context(), a.Ref, stale, d)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("stale forced delete: %v", err)
	}
}

// A new stack with the old name has a different ID. Only a declaration
// that names the new ID can block its delete.
func checkReplacementStack(t *testing.T, s followerStore, ns namespace.Namespace, tr trigger.Trigger) {
	t.Helper()
	ctx := t.Context()
	replacement := newStack(ns.Name, "web", "prod")
	if err := s.CreateStack(ctx, replacement, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	tr.Source.ID = replacement.ID.String()
	tr.ID = "replacement"
	entry := deleteEntry(ns.Name)
	entry.Action = "trigger:put"
	if err := s.Triggers().Put(ctx, tr, ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}
	d := inventory.Deletion{Entry: deleteEntry(ns.Name), PurgeAfter: purgeAt()}
	remove := func() error { return s.DeleteStack(ctx, replacement.Ref, ns.Fence(), stack.EmptyGuard(), d) }
	if err := remove(); !errors.Is(err, dependency.ErrHasDependents) {
		t.Fatalf("delete with follower: %v", err)
	}
	entry.Action = "trigger:delete"
	if err := s.Triggers().Delete(ctx, ns.Name, tr.ID, ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}
	if err := remove(); err != nil {
		t.Fatalf("delete after removal: %v", err)
	}
}

func lastFollowerSequence(t *testing.T, s followerStore, ns namespace.Name) int64 {
	t.Helper()
	page, err := s.List(t.Context(), ns, audit.Page{Size: 1, Before: 0})
	if err != nil || len(page.Entries) != 1 {
		t.Fatal("cannot read last audit entry")
	}
	return page.Entries[0].Sequence
}

func checkFollowerAudit(t *testing.T, s followerStore, source graph.Unit) {
	t.Helper()
	page, err := s.List(t.Context(), source.Namespace, audit.Page{Size: 1, Before: 0})
	if err != nil || len(page.Entries) != 1 {
		t.Fatalf("read delete entry: %v", err)
	}
	e := page.Entries[0]
	if e.ObjectID != source.ID || len(e.Changes) != 1 || e.Changes[0].Key != "dependents" || e.Changes[0].New != "1" {
		t.Fatal("missing dependent count")
	}
}

func checkFollowerScope(t *testing.T, s followerStore, source graph.Unit) {
	t.Helper()
	for _, u := range []graph.Unit{
		{Namespace: "elsewhere", Tool: source.Tool, ID: source.ID},
		{Namespace: source.Namespace, Tool: "opentofu", ID: source.ID},
	} {
		edges, err := s.Edges(t.Context(), []graph.Unit{u}, graph.Downstream, now(), 1)
		if err != nil || len(edges) != 0 {
			t.Fatalf("wrong scope: %v, %v", edges, err)
		}
	}
}

func checkInvalidFollowers(t *testing.T, s followerStore, ns namespace.Namespace, tr trigger.Trigger) {
	t.Helper()
	entry := deleteEntry(ns.Name)
	entry.Action = "trigger:put"
	ctx := t.Context()
	bad := tr
	bad.Source.Namespace = "elsewhere"
	if err := s.Triggers().Put(ctx, bad, ns.Fence(), entry); !errors.Is(err, trigger.ErrInvalid) {
		t.Fatalf("cross-namespace save: %v", err)
	}
	bad = tr
	bad.Source = tr.Unit
	if err := s.Triggers().Put(ctx, bad, ns.Fence(), entry); !errors.Is(err, trigger.ErrCycle) {
		t.Fatalf("self reference: %v", err)
	}
}

func checkDependents(t *testing.T, sources graph.Sources, tr trigger.Trigger, n, hidden int) {
	t.Helper()
	source, follower := tr.Source, tr.Unit
	res, err := graph.Dependents(t.Context(), sources, source)
	if err != nil || len(res.Edges) != n || len(res.Nodes) != n || res.Complete.Hidden != hidden {
		t.Fatalf("dependents: %+v, %v", res, err)
	}
	if n > 0 &&
		(res.Edges[0].Source != source || res.Edges[0].Dependent != follower || res.Edges[0].Evidence != "declared") {
		t.Fatal("wrong declaration")
	}
}

func checkWorkspaceFollower(
	t *testing.T,
	s followerStore,
	ns namespace.Namespace,
	c workspace.Workspace,
	tr trigger.Trigger,
) {
	t.Helper()
	ctx := t.Context()
	follower, other := tr.Unit, tr.Source
	edges, err := s.Edges(ctx, []graph.Unit{follower}, graph.Upstream, now(), 1)
	if err != nil || len(edges) != 1 || edges[0].Source != other {
		t.Fatalf("upstream: %v, %v", edges, err)
	}
	checked, err := workspace.NewCheckedState(c.ID, "", workspace.ResourcesNone)
	if err != nil {
		t.Fatal(err)
	}
	before := lastFollowerSequence(t, s, ns.Name)
	d := inventory.Deletion{Entry: workspaceDeleteEntry(ns.Name), PurgeAfter: purgeAt()}
	guard := workspace.DeleteGuard{State: checked, Mode: workspace.DeleteSafe}
	safeErr := s.DeleteWorkspace(ctx, c.Ref, guard, ns.Fence(), d)
	if !errors.Is(safeErr, dependency.ErrHasDependents) || lastFollowerSequence(t, s, ns.Name) != before {
		t.Fatalf("safe delete with a follower = %v, want ErrHasDependents and no entry", safeErr)
	}
	deleteErr := workspacetest.ForceDelete(
		ctx, s,
		c.Ref,
		ns.Fence(),
		inventory.Deletion{Entry: workspaceDeleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if deleteErr != nil {
		t.Fatal(deleteErr)
	}
	checkFollowerAudit(t, s, other)
}
