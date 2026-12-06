// This test is internal: the guard that it checks is not reachable through the public API.

package conflictcheck

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// TestInputConflictRefusesAGraphThatIsNotProvable proves that inputConflict
// refuses a graph that is not provable by itself. Check gives the same answer
// without this check, because ProveReplaceDisjoint refuses the graph too, so
// only a direct call shows the guard.
func TestInputConflictRefusesAGraphThatIsNotProvable(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	ops := []reviewrequest.Operation{{Address: "aws_instance.web", Kind: reviewrequest.OperationUpdate}}

	provable, err := reviewrequest.NewPlanGraph(ops, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	unprovable, err := reviewrequest.NewPlanGraph(ops, nil, nil, []string{"aws_instance.web"})
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	good := reviewrequest.PlanClosure{Unit: unit, Operations: ops, UnseenReaders: 0, Graph: provable}
	bad := reviewrequest.PlanClosure{Unit: unit, Operations: ops, UnseenReaders: 0, Graph: unprovable}

	if _, hit := inputConflict(good, good); hit {
		t.Fatal("inputConflict(good, good) = a conflict, want none")
	}

	for name, pair := range map[string][2]reviewrequest.PlanClosure{"first": {bad, good}, "second": {good, bad}} {
		res, hit := inputConflict(pair[0], pair[1])
		if !hit || res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
			t.Fatalf("%s: inputConflict() = %+v, %v, want closure-unproven", name, res, hit)
		}
	}
}
