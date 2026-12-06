// Package conflictcheck is the first adapter of the ConflictChecker port. It
// proves a plan pair disjoint only when the plans change separate resources
// with no shared read, and when each replacement passes the closure test.
package conflictcheck

import (
	"context"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// Checker is the first adapter of reviewrequest.ConflictChecker. It proves
// disjoint only two cases: two plans of create and update operations on
// separate addresses with no shared read, and a replacement whose closure
// stays in its own plan. Each other case, each unseen reader and each error
// is a conflict. The zero value is ready to use.
type Checker struct{}

var _ reviewrequest.ConflictChecker = Checker{}

// Check compares a and b and answers a conflict for each case that it cannot
// prove disjoint. It returns ErrInvalid for a plan with no unit or no
// operations.
func (Checker) Check(ctx context.Context, a, b reviewrequest.PlanClosure) (reviewrequest.ConflictResult, error) {
	if err := ctx.Err(); err != nil {
		return reviewrequest.ConflictResult{}, fmt.Errorf("check plans: %w", err)
	}

	if err := validatePlan(a); err != nil {
		return reviewrequest.ConflictResult{}, err
	}

	if err := validatePlan(b); err != nil {
		return reviewrequest.ConflictResult{}, err
	}

	if res, ok := planConflict(a); ok {
		return res, nil
	}

	if res, ok := planConflict(b); ok {
		return res, nil
	}

	if res, ok := inputConflict(a, b); ok {
		return res, nil
	}

	if res := reviewrequest.ProveReplaceDisjoint(a.Graph, b.Graph); !res.Disjoint {
		return res, nil
	}

	if res, ok := sharedAddress(a, b); ok {
		return res, nil
	}

	return reviewrequest.ConflictResult{Disjoint: true, Resources: nil, Reason: ""}, nil
}

// validatePlan checks the input that the port refuses with ErrInvalid.
func validatePlan(plan reviewrequest.PlanClosure) error {
	if !plan.Unit.IsUnit() || len(plan.Operations) == 0 {
		return fmt.Errorf("%w: a plan has no unit or no operation", reviewrequest.ErrInvalid)
	}

	if plan.UnseenReaders < 0 {
		return fmt.Errorf("%w: a plan has a negative unseen reader count", reviewrequest.ErrInvalid)
	}

	return nil
}

// inputConflict reports a conflict for a plan pair that the checker cannot
// prove: a graph that does not match its plan, an unseen reader or an
// unprovable graph.
func inputConflict(a, b reviewrequest.PlanClosure) (reviewrequest.ConflictResult, bool) {
	// Defense in depth: the plan graph is the proof of the closure, so it must
	// name the same operations as the plan. This check stays so that a caller
	// cannot pass a graph that hides an operation, and it does not rely on the
	// caller.
	if !graphMatches(a) || !graphMatches(b) {
		return conflict(reviewrequest.ReasonClosureUnproven, nil), true
	}

	if a.UnseenReaders > 0 || b.UnseenReaders > 0 {
		return conflict(reviewrequest.ReasonClosureUnproven, nil), true
	}

	// Defense in depth: ProveReplaceDisjoint refuses a graph that is not
	// provable too. This check stays so that the checker never depends on that
	// function for the answer, and it does not rely on it.
	if !a.Graph.Provable() || !b.Graph.Provable() {
		return conflict(reviewrequest.ReasonClosureUnproven, nil), true
	}

	return reviewrequest.ConflictResult{Disjoint: false, Resources: nil, Reason: ""}, false
}

// planConflict reports a conflict for an operation that the checker never
// proves disjoint, or for a kind that it does not know.
func planConflict(plan reviewrequest.PlanClosure) (reviewrequest.ConflictResult, bool) {
	for _, op := range plan.Operations {
		// Defense in depth: NewPlanGraph refuses a kind that it does not know,
		// and graphMatches catches a plan whose graph names another kind. This
		// check runs first and stays so that the checker never answers
		// disjoint for a kind that it does not know, without help from those
		// layers.
		if op.Kind == reviewrequest.OperationDelete || !op.Kind.Valid() {
			return conflict(reviewrequest.ReasonClosureUnproven, []string{op.Address}), true
		}
	}

	return reviewrequest.ConflictResult{Disjoint: false, Resources: nil, Reason: ""}, false
}

// graphMatches reports whether the operation set of the graph is the
// operation set of the plan.
func graphMatches(plan reviewrequest.PlanClosure) bool {
	graphOps := plan.Graph.Operations()
	if len(graphOps) != len(plan.Operations) {
		return false
	}

	kinds := make(map[string]reviewrequest.OperationKind, len(graphOps))
	for _, op := range graphOps {
		kinds[op.Address] = op.Kind
	}

	for _, op := range plan.Operations {
		kind, ok := kinds[op.Address]
		if !ok || kind != op.Kind {
			return false
		}
	}

	return true
}

// sharedAddress reports the first address that one plan reads and the other
// writes, or that both plans write. It compares addresses without their
// instance keys, so a read of "aws_instance.web" meets a write of
// "aws_instance.web[0]".
func sharedAddress(a, b reviewrequest.PlanClosure) (reviewrequest.ConflictResult, bool) {
	aWrites := normalizedSet(writeAddresses(a.Operations))
	bWrites := normalizedSet(writeAddresses(b.Operations))
	aReads := a.Graph.Reads()
	bReads := b.Graph.Reads()

	if address, ok := firstAddress(sortedIntersection(aWrites, bWrites)); ok {
		return conflict(reviewrequest.ReasonClosureReachesOtherPlan, []string{address}), true
	}

	if address, ok := firstAddress(sortedReadIntersection(aReads, bWrites)); ok {
		return conflict(reviewrequest.ReasonClosureReachesOtherPlan, []string{address}), true
	}

	if address, ok := firstAddress(sortedReadIntersection(bReads, aWrites)); ok {
		return conflict(reviewrequest.ReasonClosureReachesOtherPlan, []string{address}), true
	}

	return reviewrequest.ConflictResult{Disjoint: false, Resources: nil, Reason: ""}, false
}

// firstAddress returns the first address of addresses.
func firstAddress(addresses []string) (string, bool) {
	if len(addresses) == 0 {
		return "", false
	}

	return addresses[0], true
}

// writeAddresses returns the addresses that the operations change.
func writeAddresses(operations []reviewrequest.Operation) []string {
	out := make([]string, 0, len(operations))

	for _, op := range operations {
		out = append(out, op.Address)
	}

	return out
}

// normalizedSet returns the set of the addresses without their instance keys.
func normalizedSet(addresses []string) map[string]struct{} {
	out := make(map[string]struct{}, len(addresses))

	for _, address := range addresses {
		out[reviewrequest.NormalizeAddress(address)] = struct{}{}
	}

	return out
}

// sortedIntersection returns the sorted normalized addresses that both sets
// hold.
func sortedIntersection(a, b map[string]struct{}) []string {
	out := make([]string, 0, min(len(a), len(b)))

	for address := range a {
		if _, ok := b[address]; ok {
			out = append(out, address)
		}
	}

	slices.Sort(out)

	return out
}

// sortedReadIntersection returns the sorted normalized addresses that one read
// list and one normalized write set both hold.
func sortedReadIntersection(reads []string, writes map[string]struct{}) []string {
	var out []string

	for _, address := range reads {
		normalized := reviewrequest.NormalizeAddress(address)
		if _, ok := writes[normalized]; ok {
			out = append(out, normalized)
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// conflict returns a conflict result with the reason and the sorted
// resources.
func conflict(reason string, resources []string) reviewrequest.ConflictResult {
	slices.Sort(resources)

	return reviewrequest.ConflictResult{
		Disjoint:  false,
		Resources: slices.Compact(resources),
		Reason:    reason,
	}
}
