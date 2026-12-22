package triggerstore_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
)

func deleteSource() graph.Unit {
	return graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-private"}
}

// wantRefusal checks that err is a refusal of a delete that names count followers.
func wantRefusal(t *testing.T, err error, count int64) {
	t.Helper()

	dep, ok := errors.AsType[*dependency.DependentsError](err)
	if !ok || dep.Source != deleteSource() || dep.Count != count || !errors.Is(err, dependency.ErrHasDependents) {
		t.Fatalf("CheckDeleteFollowers = %v, want a refusal with count %d", err, count)
	}
}

func TestCheckDeleteFollowersRefusesANormalDelete(t *testing.T) {
	t.Parallel()

	for _, count := range []int64{1, 2, 7} {
		var e audit.Entry

		wantRefusal(
			t,
			triggerstore.CheckDeleteFollowers(&e, deleteSource(), count, triggerstore.NormalDelete, failedRead),
			count,
		)

		if len(e.Changes) != 0 {
			t.Errorf("count %d: a refused delete wrote changes %+v", count, e.Changes)
		}
	}
}

func TestCheckDeleteFollowersWithoutFollowers(t *testing.T) {
	t.Parallel()

	for _, mode := range []triggerstore.DeleteMode{triggerstore.NormalDelete, triggerstore.ForcedDelete} {
		var e audit.Entry

		err := triggerstore.CheckDeleteFollowers(
			&e,
			deleteSource(),
			0,
			mode,
			unexpectedRead,
		)
		if err != nil || len(e.Changes) != 0 {
			t.Errorf("mode %d: err = %v, changes = %+v, want nil and none", mode, err, e.Changes)
		}
	}
}

func TestCheckDeleteFollowersRecordsAForcedDelete(t *testing.T) {
	t.Parallel()

	var e audit.Entry

	err := triggerstore.CheckDeleteFollowers(
		&e,
		deleteSource(),
		3,
		triggerstore.ForcedDelete,
		unexpectedRead,
	)
	if err != nil {
		t.Fatalf("CheckDeleteFollowers = %v, want nil", err)
	}

	if len(e.Changes) != 1 || e.Changes[0].Key != "dependents" || e.Changes[0].New != "3" {
		t.Fatalf("changes = %+v, want dependents = 3", e.Changes)
	}
}

func unexpectedRead() ([]graph.Edge, error) {
	panic("unexpected follower read")
}

func failedRead() ([]graph.Edge, error) {
	return nil, dependency.ErrReadFollowers
}

func TestCheckDeleteFollowersEvidence(t *testing.T) {
	t.Parallel()
	source := deleteSource()
	var edge graph.Edge
	edge.Source = source
	edge.Dependent = graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-canary"}
	other, foreign, wrong, invalid, self := edge, edge, edge, edge, edge
	other.Dependent.ID = "stk-other"
	foreign.Dependent.Namespace = "other"
	wrong.Source.ID = "stk-other"
	invalid.Dependent.ID = "bad/id"
	self.Dependent = source
	for _, tc := range []struct {
		name  string
		edges []graph.Edge
		err   error
		count int64
	}{
		{"failed", []graph.Edge{edge}, dependency.ErrReadFollowers, 1},
		{"short", []graph.Edge{edge}, nil, 2},
		{"extra", []graph.Edge{edge, other}, nil, 1},
		{"duplicate", []graph.Edge{edge, edge}, nil, 2},
		{"foreign", []graph.Edge{foreign}, nil, 1},
		{"wrong source", []graph.Edge{wrong}, nil, 1},
		{"invalid", []graph.Edge{invalid}, nil, 1},
		{"self", []graph.Edge{self}, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var entry audit.Entry
			err := triggerstore.CheckDeleteFollowers(
				&entry,
				source,
				tc.count,
				triggerstore.NormalDelete,
				func() ([]graph.Edge, error) { return tc.edges, tc.err },
			)
			wantRefusal(t, err, tc.count)
			blocked, _ := errors.AsType[*dependency.DependentsError](err)
			if blocked == nil || blocked.Followers() != nil || len(entry.Changes) != 0 {
				t.Fatal("invalid evidence escaped the refusal")
			}
		})
	}
	blocked := dependency.NewDependentsError(source, 1, func() ([]graph.Edge, error) { return []graph.Edge{edge}, nil })
	got := blocked.Followers()
	if len(got) != 1 {
		t.Fatal("missing follower")
	}
	got[0] = source
	if blocked.Followers()[0] != edge.Dependent {
		t.Fatal("caller changed the evidence")
	}
}

func TestCheckDeleteFollowersBound(t *testing.T) {
	t.Parallel()
	const count = graph.MaxEdgesPerHop + 1
	blocked := dependency.NewDependentsError(deleteSource(), count, unexpectedRead)
	wantRefusal(t, blocked, count)
}

func TestMissingFollowerEvidence(t *testing.T) {
	t.Parallel()
	wantRefusal(t, dependency.NewDependentsError(deleteSource(), 1, nil), 1)
	source := deleteSource()
	source.ID = "bad/id"
	blocked := dependency.NewDependentsError(source, 1, unexpectedRead)
	if !errors.Is(blocked, dependency.ErrHasDependents) || blocked.Count != 1 || blocked.Followers() != nil {
		t.Fatal("invalid source changed the refusal")
	}
}
