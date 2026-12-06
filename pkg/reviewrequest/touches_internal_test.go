// This test is internal: the guard that it checks is not reachable through the public API.

package reviewrequest

import "testing"

// TestTouchesClosureEdgeLoop proves that the edge loop of touchesClosure is a
// conflict by itself: the graph holds an edge to an address of the closure,
// and the index of touched addresses holds nothing. The loop above it in
// touchesClosure cannot see this graph.
func TestTouchesClosureEdgeLoop(t *testing.T) {
	t.Parallel()

	g := PlanGraph{
		ops:        nil,
		writes:     nil,
		reads:      nil,
		edges:      []Edge{{From: "aws_s3_bucket.logs", To: "aws_instance.web[0]"}},
		dependents: nil,
		unresolved: nil,
		closures:   nil,
		touched:    nil,
		provable:   true,
	}

	res, hit := g.touchesClosure("aws_instance.web", []string{"aws_instance.web"})
	if !hit || res.Disjoint || res.Reason != ReasonClosureReachesOtherPlan {
		t.Fatalf("touchesClosure() = %+v, %v, want closure-reaches-other-plan", res, hit)
	}

	if _, hit := g.touchesClosure("aws_instance.web", []string{"aws_instance.app"}); hit {
		t.Fatal("touchesClosure() hit an edge outside the closure")
	}
}
