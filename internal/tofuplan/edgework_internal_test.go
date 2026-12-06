// These tests are internal: they read the work counter of the builder, so that
// no clock decides the result.

package tofuplan

import (
	"fmt"
	"testing"
)

// hostileCount is the instance count of each hostile resource. The product of
// two counts is far above maxWork.
const hostileCount = 2000

// instanceAddresses returns hostileCount addresses with a number key.
func instanceAddresses(base string) []string {
	out := make([]string, 0, hostileCount)
	for i := range hostileCount {
		out = append(out, fmt.Sprintf("%s[%d]", base, i))
	}

	return out
}

// largeBuilder returns a builder that knows hostileCount instances of each
// named resource.
func largeBuilder(names ...string) *planBuilder {
	b := newPlanBuilder()

	for _, name := range names {
		for _, address := range instanceAddresses(name) {
			b.addInstance(address)
		}
	}

	return b
}

// TestChargeStopsAtTheBudget proves the one method of the budget: a charge
// above maxWork sets the limit, and a later charge adds no work.
func TestChargeStopsAtTheBudget(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	if !b.charge(maxWork) || b.workLimit {
		t.Fatal("charge(maxWork) must stay inside the budget")
	}

	if b.charge(1) || !b.workLimit {
		t.Fatal("charge(1) after maxWork must set the limit and return false")
	}

	work := b.work

	if b.charge(1) || b.work != work {
		t.Fatalf("charge() after the limit changed work from %d to %d, want no change", work, b.work)
	}
}

// TestAddDependenciesChargesBeforeTheLoop proves that a pair of lists above
// the budget sets the limit and records no edge and no read.
func TestAddDependenciesChargesBeforeTheLoop(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	readers := instanceAddresses("aws_instance.b")
	targets := instanceAddresses("aws_instance.a")

	b.addDependencies(readers, targets)

	if !b.workLimit {
		t.Fatal("addDependencies() left workLimit false for 4 000 000 pairs")
	}

	if len(b.edges) != 0 || len(b.reads) != 0 {
		t.Fatalf("addDependencies() recorded %d edges and %d reads, want 0: the loop must not run",
			len(b.edges), len(b.reads))
	}

	// Defense in depth: the callers stop at workLimit too. This layer must
	// add no work when a caller does not.
	work := b.work

	b.addDependencies(readers, targets)

	if b.work != work {
		t.Fatalf("addDependencies() after the limit changed work from %d to %d, want no change", work, b.work)
	}
}

// TestAddDependenciesChargesTheReads proves that the read loop is charged when
// there is no reader, as for an output.
func TestAddDependenciesChargesTheReads(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	targets := make([]string, maxWork+1)
	for i := range targets {
		targets[i] = "aws_instance.a"
	}

	b.addDependencies(nil, targets)

	if !b.workLimit || len(b.reads) != 0 {
		t.Fatalf("addDependencies() workLimit = %v, reads = %d, want true and 0", b.workLimit, len(b.reads))
	}
}

// TestAddUnresolvedOwnersChargesBeforeTheLoop proves that a list of owners
// above the budget sets the limit and marks no owner.
func TestAddUnresolvedOwnersChargesBeforeTheLoop(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	owners := make([]string, maxWork+1)
	for i := range owners {
		owners[i] = "aws_instance.a"
	}

	b.addUnresolvedOwners(owners)

	if !b.workLimit || len(b.unresolved) != 0 {
		t.Fatalf("addUnresolvedOwners() workLimit = %v, unresolved = %d, want true and 0",
			b.workLimit, len(b.unresolved))
	}
}

// TestApplyStateDependenciesStopsAtTheLimit sends distinct dependencies of two
// large resources straight to the loop. When the first entry passes the
// budget, the later entries must add no work.
func TestApplyStateDependenciesStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	const entries = 20

	names := make([]string, 0, entries+1)
	names = append(names, "aws_instance.b")
	dependencies := make([]string, entries)

	for i := range dependencies {
		dependencies[i] = fmt.Sprintf("aws_instance.a%d", i)
		names = append(names, dependencies[i])
	}

	b := largeBuilder(names...)

	b.applyStateDependencies("aws_instance.b", dependencies)

	if !b.workLimit {
		t.Fatal("applyStateDependencies() left workLimit false")
	}

	if want := hostileCount*hostileCount + hostileCount; b.work != want {
		t.Fatalf("work = %d, want %d: one charge, then a stop", b.work, want)
	}

	if b.references != 1 {
		t.Fatalf("references = %d, want 1: the entry that set the limit, then none", b.references)
	}
}

// TestApplyReferencesStopsAtTheLimit sends the same hostile shape to the
// configuration reference loop.
func TestApplyReferencesStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	const entries = 20

	names := make([]string, 0, entries)
	references := make([]string, entries)

	for i := range references {
		name := fmt.Sprintf("aws_instance.a%d", i)
		references[i] = name + ".id"
		names = append(names, name)
	}

	b := largeBuilder(names...)

	b.applyReferences("", instanceAddresses("aws_instance.b"), references)

	if !b.workLimit {
		t.Fatal("applyReferences() left workLimit false")
	}

	if want := hostileCount*hostileCount + hostileCount; b.work != want {
		t.Fatalf("work = %d, want %d: one charge, then a stop", b.work, want)
	}

	if b.references != 1 {
		t.Fatalf("references = %d, want 1: the reference that set the limit, then none", b.references)
	}
}

// TestUnknownStateDependenciesMarkTheReadersOnce sends one resource of
// hostileCount instances and hostileCount unknown entries to the loop. The
// readers are marked once for each resource: the work is one visit of each
// reader, not one visit for each entry.
func TestUnknownStateDependenciesMarkTheReadersOnce(t *testing.T) {
	t.Parallel()

	b := largeBuilder("aws_instance.b")

	dependencies := make([]string, hostileCount)
	for i := range dependencies {
		dependencies[i] = fmt.Sprintf("aws_instance.unknown%d", i)
	}

	b.applyStateDependencies("aws_instance.b", dependencies)

	if b.workLimit || b.work != hostileCount {
		t.Fatalf("work = %d, workLimit = %v, want %d and false: one mark of each reader",
			b.work, b.workLimit, hostileCount)
	}

	if b.references != hostileCount {
		t.Fatalf("references = %d, want %d: one for each distinct entry", b.references, hostileCount)
	}
}

// TestRepeatedStateDependencyIsResolvedOnce sends one entry that repeats. The
// repeats add no reference and no work.
func TestRepeatedStateDependencyIsResolvedOnce(t *testing.T) {
	t.Parallel()

	b := largeBuilder("aws_instance.b")

	dependencies := make([]string, hostileCount)
	for i := range dependencies {
		dependencies[i] = "aws_instance.unknown"
	}

	b.applyStateDependencies("aws_instance.b", dependencies)

	if b.references != 1 || b.work != hostileCount {
		t.Fatalf("references = %d, work = %d, want 1 and %d", b.references, b.work, hostileCount)
	}
}

// TestUnknownReferencesMarkTheOwnersOnce sends the same shape to the
// configuration path: hostileCount owners and hostileCount unknown references.
func TestUnknownReferencesMarkTheOwnersOnce(t *testing.T) {
	t.Parallel()

	b := newPlanBuilder()

	references := make([]string, hostileCount)
	for i := range references {
		references[i] = fmt.Sprintf("aws_instance.unknown%d.id", i)
	}

	owners := instanceAddresses("aws_instance.b")

	if !b.applyReferences("", owners, references) {
		t.Fatal("applyReferences() = false, want true for unknown references")
	}

	if b.work != 0 {
		t.Fatalf("work = %d, want 0: the caller marks the owners once", b.work)
	}

	b.addUnresolvedOwners(owners)

	if b.work != hostileCount {
		t.Fatalf("work = %d, want %d: one mark of each owner", b.work, hostileCount)
	}
}

// TestRepeatedReferenceIsResolvedOnce sends one reference that repeats. The
// repeats add no reference and no work.
func TestRepeatedReferenceIsResolvedOnce(t *testing.T) {
	t.Parallel()

	b := largeBuilder("aws_instance.b")

	references := make([]string, hostileCount)
	for i := range references {
		references[i] = "aws_instance.unknown.id"
	}

	if !b.applyReferences("", instanceAddresses("aws_instance.b"), references) {
		t.Fatal("applyReferences() = false, want true for an unknown reference")
	}

	if b.references != 1 {
		t.Fatalf("references = %d, want 1: the repeats are one reference", b.references)
	}
}

// TestConfigurationResourceMarksItsOwnersOnce sends a resource with an unknown
// reference, an expression that the decoder cannot read, and a depends_on that
// is not a list. Each of the three would mark the owners; the owners are
// marked once for each resource.
func TestConfigurationResourceMarksItsOwnersOnce(t *testing.T) {
	t.Parallel()

	b := largeBuilder("aws_instance.b")

	resource := map[string]any{
		"address": "aws_instance.b",
		"expressions": map[string]any{
			"x": map[string]any{"references": []any{"aws_instance.unknown.id"}},
		},
		"count_expression": map[string]any{"references": "not a list"},
		"depends_on":       "not a list",
	}

	if err := b.applyConfigurationResource("", resource); err != nil {
		t.Fatalf("applyConfigurationResource() error = %v", err)
	}

	// One unit for the bytes of the address, then one mark of each owner.
	if want := hostileCount + 1; b.work != want {
		t.Fatalf("work = %d, want %d: one mark of each owner", b.work, want)
	}
}
