package reviewrequest_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// TestProveReplaceDisjoint proves the cases that the closure test allows.
func TestProveReplaceDisjoint(t *testing.T) {
	t.Parallel()

	a := testGraph(t,
		[]reviewrequest.Operation{
			testOperation("aws_instance.web", reviewrequest.OperationReplaceDeleteFirst),
			testOperation("aws_instance.app", reviewrequest.OperationUpdate),
		},
		nil,
		[]reviewrequest.Edge{{From: "aws_instance.app", To: "aws_instance.web"}},
		nil,
	)

	b := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_s3_bucket.logs", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	if res := reviewrequest.ProveReplaceDisjoint(a, b); !res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint(a, b) = %+v, want disjoint", res)
	}

	if res := reviewrequest.ProveReplaceDisjoint(b, a); !res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint(b, a) = %+v, want disjoint", res)
	}
}

// TestProveReplaceDisjointHostile proves that a graph that the checker cannot
// prove is a conflict.
func TestProveReplaceDisjointHostile(t *testing.T) {
	t.Parallel()

	other := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_s3_bucket.logs", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	tests := []struct {
		name  string
		graph func(t *testing.T) reviewrequest.PlanGraph
	}{
		{
			name:  "the zero value",
			graph: func(t *testing.T) reviewrequest.PlanGraph { t.Helper(); return reviewrequest.PlanGraph{} },
		},
		{
			name: "an unresolved expression outside every closure",
			graph: func(t *testing.T) reviewrequest.PlanGraph {
				t.Helper()

				return testGraph(t,
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationReplaceCreateFirst),
					},
					nil, nil,
					[]string{"module.app.output"},
				)
			},
		},
		{
			name: "a data source outside every closure",
			graph: func(t *testing.T) reviewrequest.PlanGraph {
				t.Helper()

				return testGraph(t,
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationReplaceCreateFirst),
					},
					[]string{"data.aws_ami.ubuntu"},
					nil, nil,
				)
			},
		},
		{
			name: "a data source inside the closure",
			graph: func(t *testing.T) reviewrequest.PlanGraph {
				t.Helper()

				return testGraph(t,
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationReplaceCreateFirst),
					},
					nil,
					[]reviewrequest.Edge{{From: "data.aws_ami.ubuntu", To: "aws_instance.web"}},
					nil,
				)
			},
		},
		{
			name: "a provider configured from the replaced address",
			graph: func(t *testing.T) reviewrequest.PlanGraph {
				t.Helper()

				return testGraph(t,
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationReplaceCreateFirst),
					},
					nil,
					[]reviewrequest.Edge{{From: "provider.aws", To: "aws_instance.web"}},
					nil,
				)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res := reviewrequest.ProveReplaceDisjoint(tc.graph(t), other)
			if res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
				t.Fatalf("ProveReplaceDisjoint(a, other) = %+v, want closure-unproven", res)
			}
		})
	}
}

// TestProveReplaceDisjointLimit proves that a closure above the node limit is
// a conflict.
func TestProveReplaceDisjointLimit(t *testing.T) {
	t.Parallel()

	const nodes = 60_000

	ops := make([]reviewrequest.Operation, 0, nodes)
	ops = append(ops, testOperation("aws_instance.n0", reviewrequest.OperationReplaceDeleteFirst))

	for i := 1; i < nodes; i++ {
		ops = append(ops, testOperation(fmt.Sprintf("aws_instance.n%d", i), reviewrequest.OperationUpdate))
	}

	edges := make([]reviewrequest.Edge, 0, nodes)

	for i := 1; i < nodes; i++ {
		edges = append(edges, reviewrequest.Edge{
			From: fmt.Sprintf("aws_instance.n%d", i),
			To:   fmt.Sprintf("aws_instance.n%d", i-1),
		})
	}

	a := testGraph(t, ops, nil, edges, nil)
	other := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_s3_bucket.logs", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	res := reviewrequest.ProveReplaceDisjoint(a, other)
	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
		t.Fatalf("ProveReplaceDisjoint(a, other) = %+v, want closure-unproven", res)
	}
}

// TestProveReplaceDisjointEdgeLimit proves that a closure above the edge limit
// is a conflict.
func TestProveReplaceDisjointEdgeLimit(t *testing.T) {
	t.Parallel()

	const layer = 450

	ops := make([]reviewrequest.Operation, 0, 2*layer+1)
	ops = append(ops, testOperation("aws_instance.n0", reviewrequest.OperationReplaceDeleteFirst))

	edges := make([]reviewrequest.Edge, 0, layer*layer+layer)

	for i := range layer {
		first := fmt.Sprintf("aws_instance.a%d", i)
		ops = append(ops, testOperation(first, reviewrequest.OperationUpdate))
		edges = append(edges, reviewrequest.Edge{From: first, To: "aws_instance.n0"})

		second := fmt.Sprintf("aws_instance.b%d", i)
		ops = append(ops, testOperation(second, reviewrequest.OperationUpdate))

		for j := range layer {
			edges = append(edges, reviewrequest.Edge{
				From: second,
				To:   fmt.Sprintf("aws_instance.a%d", j),
			})
		}
	}

	a := testGraph(t, ops, nil, edges, nil)
	other := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_s3_bucket.logs", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	res := reviewrequest.ProveReplaceDisjoint(a, other)
	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureUnproven {
		t.Fatalf("ProveReplaceDisjoint(a, other) = %+v, want closure-unproven", res)
	}
}

// TestProveReplaceDisjointReaches proves that a closure that reaches the
// other plan through three hops is a conflict that names both addresses.
func TestProveReplaceDisjointReaches(t *testing.T) {
	t.Parallel()

	a := testGraph(t,
		[]reviewrequest.Operation{
			testOperation("aws_instance.n0", reviewrequest.OperationReplaceDeleteFirst),
			testOperation("aws_instance.n1", reviewrequest.OperationUpdate),
			testOperation("aws_instance.n2", reviewrequest.OperationUpdate),
			testOperation("aws_instance.n3", reviewrequest.OperationUpdate),
		},
		nil,
		[]reviewrequest.Edge{
			{From: "aws_instance.n1", To: "aws_instance.n0"},
			{From: "aws_instance.n2", To: "aws_instance.n1"},
			{From: "aws_instance.n3", To: "aws_instance.n2"},
		},
		nil,
	)

	b := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.n3", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	res := reviewrequest.ProveReplaceDisjoint(a, b)
	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureReachesOtherPlan {
		t.Fatalf("ProveReplaceDisjoint(a, b) = %+v, want closure-reaches-other-plan", res)
	}

	for _, want := range []string{"aws_instance.n0", "aws_instance.n3"} {
		if !slices.Contains(res.Resources, want) {
			t.Fatalf("resources = %v, want %s", res.Resources, want)
		}
	}
}

// TestProveReplaceDisjointOtherNamesTheReplacedAddress proves that a
// replacement conflicts when the other plan reads or writes the replaced
// address itself.
func TestProveReplaceDisjointOtherNamesTheReplacedAddress(t *testing.T) {
	t.Parallel()

	a := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationReplaceDeleteFirst)},
		nil, nil, nil,
	)

	b := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	res := reviewrequest.ProveReplaceDisjoint(a, b)
	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureReachesOtherPlan {
		t.Fatalf("ProveReplaceDisjoint(a, b) = %+v, want closure-reaches-other-plan", res)
	}

	if !slices.Contains(res.Resources, "aws_instance.web") {
		t.Fatalf("resources = %v, want aws_instance.web", res.Resources)
	}
}

// TestProveReplaceDisjointReaderOutsideWriteSet proves that a reader outside
// the write set is a conflict.
func TestProveReplaceDisjointReaderOutsideWriteSet(t *testing.T) {
	t.Parallel()

	a := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationReplaceDeleteFirst)},
		nil,
		[]reviewrequest.Edge{{From: "aws_instance.app", To: "aws_instance.web"}},
		nil,
	)

	other := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_s3_bucket.logs", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	res := reviewrequest.ProveReplaceDisjoint(a, other)
	if res.Disjoint || res.Reason != reviewrequest.ReasonClosureNotInWriteSet {
		t.Fatalf("ProveReplaceDisjoint(a, other) = %+v, want closure-not-in-write-set", res)
	}

	if !slices.Contains(res.Resources, "aws_instance.app") {
		t.Fatalf("resources = %v, want aws_instance.app", res.Resources)
	}
}

// TestProveReplaceDisjointBothDirections proves that each direction is a
// conflict when both plans replace an address of the other.
func TestProveReplaceDisjointBothDirections(t *testing.T) {
	t.Parallel()

	a := testGraph(t,
		[]reviewrequest.Operation{
			testOperation("aws_instance.web", reviewrequest.OperationReplaceDeleteFirst),
			testOperation("aws_instance.app", reviewrequest.OperationUpdate),
		},
		nil,
		[]reviewrequest.Edge{{From: "aws_instance.app", To: "aws_instance.web"}},
		nil,
	)

	b := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.app", reviewrequest.OperationReplaceDeleteFirst)},
		nil, nil, nil,
	)

	if res := reviewrequest.ProveReplaceDisjoint(a, b); res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint(a, b) = %+v, want a conflict", res)
	}

	if res := reviewrequest.ProveReplaceDisjoint(b, a); res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint(b, a) = %+v, want a conflict", res)
	}
}

// TestNewPlanGraphRefusesHostileInput proves each guard of NewPlanGraph.
func TestNewPlanGraphRefusesHostileInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		build func() (reviewrequest.PlanGraph, error)
		want  error
	}{
		{
			name: "an empty plan",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(nil, nil, nil, nil)
			},
			want: reviewrequest.ErrPlanEmpty,
		},
		{
			name: "an address with a newline",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.web\n", reviewrequest.OperationUpdate),
					},
					nil, nil, nil,
				)
			},
			want: reviewrequest.ErrPlanAddress,
		},
		{
			name: "an address with a path escape",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("../aws_instance.web", reviewrequest.OperationUpdate),
					},
					nil, nil, nil,
				)
			},
			want: reviewrequest.ErrPlanAddress,
		},
		{
			name: "a duplicate operation",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationUpdate),
						testOperation("aws_instance.web", reviewrequest.OperationCreate),
					},
					nil, nil, nil,
				)
			},
			want: reviewrequest.ErrPlanDuplicate,
		},
		{
			name: "an operation kind that is not known",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationKind("merge")),
					},
					nil, nil, nil,
				)
			},
			want: reviewrequest.ErrPlanOperation,
		},
		{
			name: "an edge to an unknown address",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationUpdate),
					},
					nil,
					[]reviewrequest.Edge{{From: "aws_instance.web", To: "aws_instance.missing"}},
					nil,
				)
			},
			want: reviewrequest.ErrPlanEdge,
		},
		{
			name: "a self edge",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationUpdate),
					},
					nil,
					[]reviewrequest.Edge{{From: "aws_instance.web", To: "aws_instance.web"}},
					nil,
				)
			},
			want: reviewrequest.ErrPlanEdge,
		},
		{
			name: "a read with a newline",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationUpdate),
					},
					[]string{"aws_instance.web\n"},
					nil, nil,
				)
			},
			want: reviewrequest.ErrPlanAddress,
		},
		{
			name: "an unresolved token with a space",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.web", reviewrequest.OperationUpdate),
					},
					nil, nil,
					[]string{"module.app output"},
				)
			},
			want: reviewrequest.ErrPlanAddress,
		},
		{
			name: "a reference cycle",
			build: func() (reviewrequest.PlanGraph, error) {
				return reviewrequest.NewPlanGraph(
					[]reviewrequest.Operation{
						testOperation("aws_instance.a", reviewrequest.OperationUpdate),
						testOperation("aws_instance.b", reviewrequest.OperationUpdate),
					},
					nil,
					[]reviewrequest.Edge{
						{From: "aws_instance.a", To: "aws_instance.b"},
						{From: "aws_instance.b", To: "aws_instance.a"},
					},
					nil,
				)
			},
			want: reviewrequest.ErrPlanEdge,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := tc.build(); !errors.Is(err, tc.want) {
				t.Fatalf("NewPlanGraph() error = %v, want %v", err, tc.want)
			}
		})
	}
}

// testGraph returns the plan graph of a fixture, and fails when the fixture is
// not valid.
func testGraph(
	t *testing.T,
	ops []reviewrequest.Operation,
	reads []string,
	edges []reviewrequest.Edge,
	unresolved []string,
) reviewrequest.PlanGraph {
	t.Helper()

	graph, err := reviewrequest.NewPlanGraph(ops, reads, edges, unresolved)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	return graph
}

// testOperation returns one operation.
func testOperation(address string, kind reviewrequest.OperationKind) reviewrequest.Operation {
	return reviewrequest.Operation{Address: address, Kind: kind}
}

// TestProveReplaceDisjointCountedAddressMeetsInstance proves that a read or a
// write of a resource address with no instance key meets a write or a read of
// an instance of the same resource, in both directions.
func TestProveReplaceDisjointCountedAddressMeetsInstance(t *testing.T) {
	t.Parallel()

	replaced := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationReplaceDeleteFirst)},
		nil, nil, nil,
	)

	for _, other := range []string{"aws_instance.web[0]", `aws_instance.web["a"]`} {
		t.Run(other, func(t *testing.T) {
			t.Parallel()

			writer := testGraph(t,
				[]reviewrequest.Operation{testOperation(other, reviewrequest.OperationUpdate)},
				nil, nil, nil,
			)
			reader := testGraph(t,
				[]reviewrequest.Operation{testOperation("aws_s3_bucket.logs", reviewrequest.OperationUpdate)},
				[]string{other}, nil, nil,
			)

			for name, b := range map[string]reviewrequest.PlanGraph{"write": writer, "read": reader} {
				if res := reviewrequest.ProveReplaceDisjoint(replaced, b); res.Disjoint {
					t.Fatalf("%s of %s: ProveReplaceDisjoint = %+v, want a conflict", name, other, res)
				}

				if res := reviewrequest.ProveReplaceDisjoint(b, replaced); res.Disjoint && name == "write" {
					t.Fatalf("%s of %s reversed: ProveReplaceDisjoint = %+v, want a conflict", name, other, res)
				}
			}
		})
	}
}

// TestProveReplaceDisjointOtherResourceStaysDisjoint proves that the
// normalization does not join resources with a shared name prefix.
func TestProveReplaceDisjointOtherResourceStaysDisjoint(t *testing.T) {
	t.Parallel()

	a := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationReplaceDeleteFirst)},
		nil, nil, nil,
	)
	b := testGraph(t,
		[]reviewrequest.Operation{testOperation("aws_instance.web2[0]", reviewrequest.OperationUpdate)},
		nil, nil, nil,
	)

	if res := reviewrequest.ProveReplaceDisjoint(a, b); !res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint = %+v, want disjoint", res)
	}
}
