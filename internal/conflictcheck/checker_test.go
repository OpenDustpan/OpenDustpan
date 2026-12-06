package conflictcheck_test

import (
	"context"
	"errors"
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
// checker does not know is a conflict that names the address. NewPlanGraph
// refuses such a kind, so the graph here names the same address with a known
// kind. The kind check of the checker runs before the graph check.
func TestCheckerUnknownKindIsConflict(t *testing.T) {
	t.Parallel()

	ops := []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationKind("merge"),
	}}

	graph, err := reviewrequest.NewPlanGraph(
		[]reviewrequest.Operation{{
			Address: "aws_instance.web",
			Kind:    reviewrequest.OperationUpdate,
		}},
		nil, nil, nil,
	)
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

	a := testPlanClosure(t, graph, ops)
	b := testPlanClosure(t, otherGraph, otherOps)

	res, err := conflictcheck.Checker{}.Check(t.Context(), a, b)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}

	if res.Disjoint {
		t.Fatalf("Check() = %+v, want a conflict for an unknown kind", res)
	}

	if res.Reason != reviewrequest.ReasonClosureUnproven {
		t.Fatalf("reason = %q, want %q", res.Reason, reviewrequest.ReasonClosureUnproven)
	}

	// Only the kind check of the checker names the address. The graph
	// mismatch check gives no address, so this fails without the kind check.
	if len(res.Resources) != 1 || res.Resources[0] != "aws_instance.web" {
		t.Fatalf("resources = %v, want [aws_instance.web]", res.Resources)
	}
}

// TestCheckerZeroGraphIsConflict proves that a plan closure with no graph is a
// conflict, not an error.
func TestCheckerZeroGraphIsConflict(t *testing.T) {
	t.Parallel()

	a := testPlanClosure(t, reviewrequest.PlanGraph{}, []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationUpdate,
	}})
	b := testPlanClosure(t, testGraphOf(t, "aws_s3_bucket.logs"), []reviewrequest.Operation{{
		Address: "aws_s3_bucket.logs",
		Kind:    reviewrequest.OperationUpdate,
	}})

	res, err := conflictcheck.Checker{}.Check(t.Context(), a, b)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}

	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
		t.Fatalf("Check() = %+v, want closure-unproven", res)
	}
}

// TestCheckerGraphThatOmitsAnOperationIsConflict proves that a graph that does
// not name each operation of its plan is a conflict.
func TestCheckerGraphThatOmitsAnOperationIsConflict(t *testing.T) {
	t.Parallel()

	ops := []reviewrequest.Operation{
		{Address: "aws_instance.web", Kind: reviewrequest.OperationUpdate},
		{Address: "aws_instance.app", Kind: reviewrequest.OperationUpdate},
	}

	a := testPlanClosure(t, testGraphOf(t, "aws_instance.web"), ops)
	b := testPlanClosure(t, testGraphOf(t, "aws_s3_bucket.logs"), []reviewrequest.Operation{{
		Address: "aws_s3_bucket.logs",
		Kind:    reviewrequest.OperationUpdate,
	}})

	res, err := conflictcheck.Checker{}.Check(t.Context(), a, b)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}

	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
		t.Fatalf("Check() = %+v, want closure-unproven", res)
	}
}

// TestCheckerProviderEdgeIsConflict proves that a provider configured from the
// replaced instance is a conflict.
func TestCheckerProviderEdgeIsConflict(t *testing.T) {
	t.Parallel()

	ops := []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationReplaceDeleteFirst,
	}}

	graph, err := reviewrequest.NewPlanGraph(
		ops,
		nil,
		[]reviewrequest.Edge{{From: "provider.aws", To: "aws_instance.web"}},
		nil,
	)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	a := testPlanClosure(t, graph, ops)
	b := testPlanClosure(t, testGraphOf(t, "aws_s3_bucket.logs"), []reviewrequest.Operation{{
		Address: "aws_s3_bucket.logs",
		Kind:    reviewrequest.OperationUpdate,
	}})

	res, err := conflictcheck.Checker{}.Check(t.Context(), a, b)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}

	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
		t.Fatalf("Check() = %+v, want closure-unproven", res)
	}
}

// TestCheckerNegativeUnseenReaderIsInvalid proves that a negative unseen
// reader count is invalid.
func TestCheckerNegativeUnseenReaderIsInvalid(t *testing.T) {
	t.Parallel()

	ops := []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationUpdate,
	}}

	a := testPlanClosure(t, testGraphOf(t, "aws_instance.web"), ops)
	a.UnseenReaders = -1

	b := testPlanClosure(t, testGraphOf(t, "aws_s3_bucket.logs"), []reviewrequest.Operation{{
		Address: "aws_s3_bucket.logs",
		Kind:    reviewrequest.OperationUpdate,
	}})

	if _, err := (conflictcheck.Checker{}).Check(t.Context(), a, b); !errors.Is(err, reviewrequest.ErrInvalid) {
		t.Fatalf("Check() error = %v, want ErrInvalid", err)
	}
}

// TestCheckerCanceledContextIsAnError proves that a canceled context gives an
// error and no result.
func TestCheckerCanceledContextIsAnError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	ops := []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationUpdate,
	}}

	a := testPlanClosure(t, testGraphOf(t, "aws_instance.web"), ops)

	res, err := (conflictcheck.Checker{}).Check(ctx, a, a)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Check() error = %v, want context.Canceled", err)
	}

	if res.Disjoint || res.Resources != nil || res.Reason != "" {
		t.Fatalf("Check() = %+v, want no result", res)
	}
}

// testPlanClosure returns one plan closure with the graph and the operations.
func testPlanClosure(
	t *testing.T, graph reviewrequest.PlanGraph, ops []reviewrequest.Operation,
) reviewrequest.PlanClosure {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return reviewrequest.PlanClosure{
		Unit:          unit,
		Operations:    ops,
		UnseenReaders: 0,
		Graph:         graph,
	}
}

// testGraphOf returns the graph of one update operation.
func testGraphOf(t *testing.T, address string) reviewrequest.PlanGraph {
	t.Helper()

	graph, err := reviewrequest.NewPlanGraph(
		[]reviewrequest.Operation{{Address: address, Kind: reviewrequest.OperationUpdate}},
		nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	return graph
}

// TestCheckerCountedAddressMeetsInstance proves that the checker refuses a
// replaced address with no instance key against a write of one of its
// instances. This plan pair holds a replace, so ProveReplaceDisjoint decides
// the answer. TestCheckerSharedAddressMeetsInstance covers the checker layer
// with no replace.
func TestCheckerCountedAddressMeetsInstance(t *testing.T) {
	t.Parallel()

	replaceOps := []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationReplaceDeleteFirst,
	}}
	otherOps := []reviewrequest.Operation{{
		Address: "aws_instance.web[0]",
		Kind:    reviewrequest.OperationUpdate,
	}}

	a := testPlanClosure(t, testGraphOfOps(t, replaceOps), replaceOps)
	b := testPlanClosure(t, testGraphOfOps(t, otherOps), otherOps)

	res, err := conflictcheck.Checker{}.Check(t.Context(), a, b)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}

	if res.Disjoint {
		t.Fatalf("Check() = %+v, want a conflict", res)
	}
}

// testGraphOfOps returns the graph of a list of operations.
func testGraphOfOps(t *testing.T, ops []reviewrequest.Operation) reviewrequest.PlanGraph {
	t.Helper()

	graph, err := reviewrequest.NewPlanGraph(ops, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	return graph
}

// TestCheckerGraphThatIsNotProvableIsConflict proves that the checker refuses
// a graph that is not provable, with its own check and without
// ProveReplaceDisjoint. The graph names the same operations as the plan and
// has no unseen reader, so only the provable check can catch it.
func TestCheckerGraphThatIsNotProvableIsConflict(t *testing.T) {
	t.Parallel()

	ops := []reviewrequest.Operation{{
		Address: "aws_instance.web",
		Kind:    reviewrequest.OperationReplaceDeleteFirst,
	}}

	graph, err := reviewrequest.NewPlanGraph(ops, nil, nil, []string{"aws_instance.web"})
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	if graph.Provable() {
		t.Fatal("the fixture graph is provable, want a graph that is not")
	}

	a := testPlanClosure(t, graph, ops)
	b := testPlanClosure(t, testGraphOf(t, "aws_s3_bucket.logs"), []reviewrequest.Operation{{
		Address: "aws_s3_bucket.logs",
		Kind:    reviewrequest.OperationUpdate,
	}})

	for name, pair := range map[string][2]reviewrequest.PlanClosure{"first": {a, b}, "second": {b, a}} {
		res, err := conflictcheck.Checker{}.Check(t.Context(), pair[0], pair[1])
		if err != nil {
			t.Fatalf("%s: Check() error = %v", name, err)
		}

		if res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
			t.Fatalf("%s: Check() = %+v, want closure-unproven", name, res)
		}
	}
}

// TestCheckerSharedAddressMeetsInstance proves that the checker joins an
// address with no instance key to an instance of it, with no replace in either
// plan, so that ProveReplaceDisjoint does not decide the answer. It covers the
// write against write case and the read against write case, both ways round.
func TestCheckerSharedAddressMeetsInstance(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]sharedAddressCase{
		"a write of the address, b write of an instance": {
			aWrite: "aws_instance.web", bWrite: "aws_instance.web[0]", aReads: nil, bReads: nil, disjoint: false,
		},
		"a write of an instance, b write of the address": {
			aWrite: "aws_instance.web[0]", bWrite: "aws_instance.web", aReads: nil, bReads: nil, disjoint: false,
		},
		"a read of an instance, b write of the address": {
			aWrite: "aws_instance.app", bWrite: "aws_instance.web",
			aReads: []string{"aws_instance.web[0]"}, bReads: nil, disjoint: false,
		},
		"a write of the address, b read of an instance": {
			aWrite: "aws_instance.web", bWrite: "aws_instance.app",
			aReads: nil, bReads: []string{"aws_instance.web[0]"}, disjoint: false,
		},
		"two different resources": {
			aWrite: "aws_instance.web[0]", bWrite: "aws_instance.api[0]", aReads: nil, bReads: nil, disjoint: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkSharedAddress(t, tc)
		})
	}
}

// sharedAddressCase is one plan pair of TestCheckerSharedAddressMeetsInstance.
type sharedAddressCase struct {
	aWrite, bWrite string
	aReads, bReads []string
	disjoint       bool
}

// checkSharedAddress runs the checker on one plan pair of two updates and
// checks the answer.
func checkSharedAddress(t *testing.T, tc sharedAddressCase) {
	t.Helper()

	aOps := []reviewrequest.Operation{{Address: tc.aWrite, Kind: reviewrequest.OperationUpdate}}
	bOps := []reviewrequest.Operation{{Address: tc.bWrite, Kind: reviewrequest.OperationUpdate}}

	aGraph, err := reviewrequest.NewPlanGraph(aOps, tc.aReads, nil, nil)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	bGraph, err := reviewrequest.NewPlanGraph(bOps, tc.bReads, nil, nil)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	res, err := conflictcheck.Checker{}.Check(t.Context(),
		testPlanClosure(t, aGraph, aOps), testPlanClosure(t, bGraph, bOps))
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}

	if res.Disjoint != tc.disjoint {
		t.Fatalf("Check() = %+v, want Disjoint = %v", res, tc.disjoint)
	}

	if !tc.disjoint && res.Reason != reviewrequest.ReasonClosureReachesOtherPlan {
		t.Fatalf("Check() reason = %q, want %q", res.Reason, reviewrequest.ReasonClosureReachesOtherPlan)
	}
}
