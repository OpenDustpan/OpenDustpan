package storetest

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/trigger"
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
	s FollowerRaceStore,
	valid trigger.Trigger,
	entry audit.Entry,
	breakRead func() error,
) {
	t.Helper()
	ctx := t.Context()
	source := valid.Source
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
	if putErr := s.Triggers().Put(ctx, valid, ns.Fence(), entry); putErr != nil {
		t.Fatal(putErr)
	}
	entry.Action = "unit:manage"
	entry.Object = "pulumi:acme/web/prod"
	d := inventory.Deletion{Entry: entry, PurgeAfter: entry.At.Add(time.Hour)}
	before := sequence(t, s, source.Namespace)
	refusal := s.DeleteStack(ctx, ref, ns.Fence(), stack.EmptyGuard(), d)
	checkDeleteConflict(t, s, source, before, refusal)
	if breakErr := breakRead(); breakErr != nil {
		t.Fatal(breakErr)
	}
	checkUnavailableEdges(t, s, source)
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

func checkDeleteConflict(t *testing.T, s audit.Store, source graph.Unit, before int64, refusal error) {
	t.Helper()
	blocked, ok := errors.AsType[*dependency.DependentsError](refusal)
	if !ok {
		t.Fatalf("delete refusal type = %T, want a follower conflict", refusal)
	}
	if blocked.Source != source || blocked.Count != 1 || blocked.Error() != "unit has dependents: 1" {
		t.Fatal("wrong source, count or message for the refused delete")
	}
	if sequence(t, s, source.Namespace) != before {
		t.Fatal("refused delete committed an audit change")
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

// FollowerRaceStore serves a follower save and a stack delete at the same time.
type FollowerRaceStore interface {
	FollowerStore
	Triggers() trigger.Store
}

// raceRounds is the number of source stacks that CheckFollowerPutDeleteRace
// uses. raceEdgeLimit is a page of edges that holds every edge of one round.
const (
	raceRounds    = 25
	raceEdgeLimit = 10
)

// raceStack creates a stack in the project race of ns.
func raceStack(t *testing.T, s FollowerRaceStore, fence namespace.Fence, name string, at time.Time) stack.Stack {
	t.Helper()

	ref, err := stack.ParseRef(fence.Namespace.String(), "race", name)
	if err != nil {
		t.Fatal(err)
	}

	st := stack.Stack{
		NamespaceID: "", CreatedAt: at, UpdatedAt: at, Tags: map[string]string{}, Ref: ref,
		ID: stack.ID(ident.NewID("stk-")), Version: 0,
	}
	if createErr := s.CreateStack(t.Context(), st, fence); createErr != nil {
		t.Fatalf("create stack %s: %v", name, createErr)
	}

	return st
}

// raceRound is one round: the save of tr, and the delete of the stack ref that
// tr follows, with the audit entry that both use as a template.
type raceRound struct {
	tr    trigger.Trigger
	ref   stack.Ref
	entry audit.Entry
}

// raceResult is the pair of errors of one round.
type raceResult struct {
	put, del error
}

// raceOnce saves the trigger of r and deletes its stack at the same time.
func raceOnce(t *testing.T, s FollowerRaceStore, fence namespace.Fence, r *raceRound) raceResult {
	t.Helper()

	putEntry := r.entry
	putEntry.Action = "trigger:put"
	putEntry.Object = "pulumi:" + r.ref.Namespace.String() + "/race/follower"

	delEntry := r.entry
	delEntry.Action = "unit:manage"
	delEntry.Object = "pulumi:" + r.ref.Namespace.String() + "/race/" + string(r.ref.Stack)

	d := inventory.Deletion{Entry: delEntry, PurgeAfter: delEntry.At.Add(time.Hour)}
	start := make(chan struct{})

	var (
		res raceResult
		wg  sync.WaitGroup
	)

	wg.Go(func() {
		<-start

		res.put = s.Triggers().Put(t.Context(), r.tr, fence, putEntry)
	})
	wg.Go(func() {
		<-start

		res.del = s.DeleteStack(t.Context(), r.ref, fence, stack.EmptyGuard(), d)
	})

	close(start)
	wg.Wait()

	return res
}

// checkRaceOutcome checks one round: the delete is done and the save is
// refused, or the delete is refused and the save is stored.
func checkRaceOutcome(t *testing.T, s FollowerRaceStore, r *raceRound, res raceResult) {
	t.Helper()

	edges, err := s.Edges(t.Context(), []graph.Unit{r.tr.Source}, graph.Downstream, time.Time{}, raceEdgeLimit)
	if err != nil {
		t.Fatalf("read edges: %v", err)
	}

	_, getErr := s.GetStack(t.Context(), r.ref)

	switch {
	case res.del == nil:
		if !errors.Is(res.put, trigger.ErrUnitGone) || !errors.Is(getErr, stack.ErrNotFound) || len(edges) != 0 {
			t.Fatalf("delete done: save = %v, get = %v, %d edges, want ErrUnitGone, ErrNotFound and 0",
				res.put, getErr, len(edges))
		}
	case errors.Is(res.del, dependency.ErrHasDependents):
		if res.put != nil || getErr != nil || len(edges) != 1 {
			t.Fatalf("delete refused: save = %v, get = %v, %d edges, want nil, nil and 1", res.put, getErr, len(edges))
		}
	default:
		t.Fatalf("delete = %v, want nil or ErrHasDependents", res.del)
	}
}

// CheckFollowerPutDeleteRace saves a follows trigger of a stack and deletes
// that stack at the same time, one stack for each round. A save and a delete
// of one namespace take the namespace row in turn, so each round must end in
// one of two ways. The delete is refused with dependency.ErrHasDependents and
// the save is stored, or the delete is done and the save is refused with
// trigger.ErrUnitGone. In both ways, no declared edge points at a deleted
// stack. entry is the template of the audit entries.
func CheckFollowerPutDeleteRace(t *testing.T, s FollowerRaceStore, ns namespace.Name, entry audit.Entry) {
	t.Helper()

	found, err := s.GetNamespace(t.Context(), ns)
	if err != nil {
		t.Fatal(err)
	}

	fence := found.Fence()

	// The follower is a stack that stays live: a delete counts only the
	// followers that exist in the inventory.
	followerStack := raceStack(t, s, fence, "follower", entry.At)
	follower := graph.Unit{Namespace: ns, Tool: stack.InventoryTool, ID: followerStack.ID.String()}

	for round := range raceRounds {
		st := raceStack(t, s, fence, fmt.Sprintf("r%d", round), entry.At)
		source := graph.Unit{Namespace: ns, Tool: stack.InventoryTool, ID: st.ID.String()}
		tr := trigger.Trigger{
			RunAsID: "", ID: trigger.ID(fmt.Sprintf("race-%d", round)), Unit: follower, Kind: trigger.KindFollows,
			Frequency: trigger.Frequency{Preset: "", Cron: ""}, Source: source, Enabled: true,
			LastSaver: "user:ada", Paths: trigger.StoredPaths(""), LastSaverID: "prn-user:ada",
		}

		r := &raceRound{tr: tr, ref: st.Ref, entry: entry}

		checkRaceOutcome(t, s, r, raceOnce(t, s, fence, r))
	}
}
