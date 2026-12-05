package conflictcheck_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/conflictcheck"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
	"opendustpan.org/opendustpan/pkg/reviewrequest/reviewrequesttest"
)

// TestCheckerRunsTheConflictSuite runs each case of the ConflictChecker
// conformance suite against the adapter.
func TestCheckerRunsTheConflictSuite(t *testing.T) {
	t.Parallel()

	reviewrequesttest.RunConflicts(t, func(t *testing.T) reviewrequest.ConflictChecker {
		t.Helper()

		return conflictcheck.Checker{}
	})
}

// TestCheckerUnknownKindIsConflict proves that an operation kind that the
// checker does not know is a conflict.
func TestCheckerUnknownKindIsConflict(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	ops := []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationKind("merge"),
	}}

	graph, err := reviewrequest.NewPlanGraph(ops, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	otherOps := []reviewrequest.Operation{{
		Address: "aws_s3_bucket.logs",
		Kind:    reviewrequest.OperationUpdate,
	}}

	otherGraph, err := reviewrequest.NewPlanGraph(otherOps, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	a := reviewrequest.PlanClosure{
		Unit:          unit,
		Operations:    ops,
		Closure:       nil,
		UnseenReaders: 0,
		Graph:         graph,
	}
	b := reviewrequest.PlanClosure{
		Unit:          unit,
		Operations:    otherOps,
		Closure:       nil,
		UnseenReaders: 0,
		Graph:         otherGraph,
	}

	res, err := conflictcheck.Checker{}.Check(t.Context(), a, b)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}

	if res.Disjoint {
		t.Fatalf("Check() = %+v, want a conflict for an unknown kind", res)
	}
}
