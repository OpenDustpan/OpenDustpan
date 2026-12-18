package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// FollowerStore serves the source, the graph and the audit log of a delete test.
type FollowerStore interface {
	namespace.Store
	graph.EdgeReader
	stack.Store
	audit.Store
}

// CheckFollowerDeleteFailures checks restored references against inventory,
// then makes the trigger table unavailable in the isolated test database.
func CheckFollowerDeleteFailures(
	t *testing.T,
	s FollowerStore,
	source graph.Unit,
	entry audit.Entry,
	breakRead func() error,
) {
	t.Helper()
	ctx := t.Context()
	ns, err := s.GetNamespace(ctx, source.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	edges, err := s.Edges(ctx, []graph.Unit{source}, graph.Downstream, time.Time{}, 1)
	if err != nil || len(edges) != 0 {
		t.Fatal("a foreign or missing follower entered the graph")
	}
	ref, err := stack.ParseRef(source.Namespace.String(), "web", "prod")
	if err != nil {
		t.Fatal(err)
	}
	entry.Action = "unit:manage"
	entry.Object = "pulumi:acme/web/prod"
	d := inventory.Deletion{Entry: entry, PurgeAfter: entry.At.Add(time.Hour)}
	if breakErr := breakRead(); breakErr != nil {
		t.Fatal(breakErr)
	}
	checkUnavailableEdges(t, s, source)
	before := sequence(t, s, source.Namespace)
	for _, remove := range []func() error{
		func() error { return s.DeleteStack(ctx, ref, ns.Fence(), stack.EmptyGuard(), d) },
		func() error { return s.ForceDeleteStack(ctx, ref, ns.Fence(), d) },
	} {
		if deleteErr := remove(); !errors.Is(deleteErr, dependency.ErrReadFollowers) {
			t.Fatal("delete did not fail closed")
		}
		got, getErr := s.GetStack(ctx, ref)
		if getErr != nil || got.ID.String() != source.ID {
			t.Fatal("failed delete changed the source")
		}
	}
	if sequence(t, s, source.Namespace) != before {
		t.Fatal("failed delete committed an audit change")
	}
}

func checkUnavailableEdges(t *testing.T, s graph.EdgeReader, source graph.Unit) {
	t.Helper()
	edges, err := s.Edges(t.Context(), []graph.Unit{source}, graph.Downstream, time.Time{}, 1)
	if !errors.Is(err, dependency.ErrReadFollowers) || err.Error() != dependency.ErrReadFollowers.Error() ||
		edges != nil {
		t.Fatal("failed read returned edges or exposed a database error")
	}
}

func sequence(t *testing.T, s audit.Store, ns namespace.Name) int64 {
	t.Helper()
	page, err := s.List(t.Context(), ns, audit.Page{Size: 1, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) == 0 {
		return 0
	}
	return page.Entries[0].Sequence
}
