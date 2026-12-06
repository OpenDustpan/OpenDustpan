// This test is internal: it reads the work counter of the builder, so that no
// clock decides the result.

package tofuplan

import (
	"fmt"
	"testing"
)

// hostileCount is the instance count of each hostile resource. The product of
// two counts is far above maxEdges.
const hostileCount = 2000

// instanceAddresses returns hostileCount addresses with a number key.
func instanceAddresses(base string) []string {
	out := make([]string, 0, hostileCount)
	for i := range hostileCount {
		out = append(out, fmt.Sprintf("%s[%d]", base, i))
	}

	return out
}

// TestAddEdgesChargesBeforeTheLoop proves that a pair of lists above the work
// budget sets the limit and records no edge. The loop must not run.
func TestAddEdgesChargesBeforeTheLoop(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	readers := instanceAddresses("aws_instance.b")
	targets := instanceAddresses("aws_instance.a")

	b.addEdges(readers, targets)

	if !b.edgeLimit {
		t.Fatal("addEdges() left edgeLimit false for 4 000 000 pairs")
	}

	if len(b.edges) != 0 {
		t.Fatalf("addEdges() recorded %d edges, want 0: the loop must not run", len(b.edges))
	}
	// Defense in depth: the callers stop at edgeLimit too. This layer must
	// add no work when a caller does not.
	work := b.edgeWork

	b.addEdges(readers, targets)

	if b.edgeWork != work {
		t.Fatalf("addEdges() after the limit changed edgeWork from %d to %d, want no change", work, b.edgeWork)
	}
}

// TestApplyStateDependenciesStopsAtTheLimit sends a repeated dependency of two
// large resources straight to the loop. When the first entry passes the work
// budget, the later entries must add no work.
func TestApplyStateDependenciesStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	for _, address := range instanceAddresses("aws_instance.a") {
		b.addInstance(address)
	}

	for _, address := range instanceAddresses("aws_instance.b") {
		b.addInstance(address)
	}

	dependencies := make([]string, 20)
	for i := range dependencies {
		dependencies[i] = "aws_instance.a"
	}

	b.applyStateDependencies("aws_instance.b", dependencies)

	if !b.edgeLimit {
		t.Fatal("applyStateDependencies() left edgeLimit false")
	}

	if want := hostileCount * hostileCount; b.edgeWork != want {
		t.Fatalf("edgeWork = %d, want %d: one charge, then a stop", b.edgeWork, want)
	}

	if b.references != 1 {
		t.Fatalf("references = %d, want 1: the entry that set the limit, then none", b.references)
	}
}

// TestApplyReferenceStopsAtTheLimit sends the same hostile shape to the
// configuration reference loop.
func TestApplyReferenceStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	for _, address := range instanceAddresses("aws_instance.a") {
		b.addInstance(address)
	}

	owners := instanceAddresses("aws_instance.b")

	for range 20 {
		b.applyReference("", owners, "aws_instance.a.id")
	}

	if !b.edgeLimit {
		t.Fatal("applyReference() left edgeLimit false")
	}

	if want := hostileCount * hostileCount; b.edgeWork != want {
		t.Fatalf("edgeWork = %d, want %d: one charge, then a stop", b.edgeWork, want)
	}

	if b.references != 1 {
		t.Fatalf("references = %d, want 1: the call that set the limit, then none", b.references)
	}
}
