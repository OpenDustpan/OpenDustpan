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

		wantRefusal(t, triggerstore.CheckDeleteFollowers(&e, deleteSource(), count, triggerstore.NormalDelete), count)

		if len(e.Changes) != 0 {
			t.Errorf("count %d: a refused delete wrote changes %+v", count, e.Changes)
		}
	}
}

func TestCheckDeleteFollowersWithoutFollowers(t *testing.T) {
	t.Parallel()

	for _, mode := range []triggerstore.DeleteMode{triggerstore.NormalDelete, triggerstore.ForcedDelete} {
		var e audit.Entry

		if err := triggerstore.CheckDeleteFollowers(&e, deleteSource(), 0, mode); err != nil || len(e.Changes) != 0 {
			t.Errorf("mode %d: err = %v, changes = %+v, want nil and none", mode, err, e.Changes)
		}
	}
}

func TestCheckDeleteFollowersRecordsAForcedDelete(t *testing.T) {
	t.Parallel()

	var e audit.Entry

	if err := triggerstore.CheckDeleteFollowers(&e, deleteSource(), 3, triggerstore.ForcedDelete); err != nil {
		t.Fatalf("CheckDeleteFollowers = %v, want nil", err)
	}

	if len(e.Changes) != 1 || e.Changes[0].Key != "dependents" || e.Changes[0].New != "3" {
		t.Fatalf("changes = %+v, want dependents = 3", e.Changes)
	}
}
