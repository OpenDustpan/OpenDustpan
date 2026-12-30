package gate

import (
	"math"
	"slices"
)

// ownershipStep says why a write of an ownership rule needs a fresh
// authentication. The zero value needs none.
type ownershipStep struct {
	// Auto holds the position of each auto entry that the write adds or changes.
	Auto []int
	// Enforced is true for a change or a delete of a rule whose stored mode or
	// new mode is ModeEnforce.
	Enforced bool
	// Weaker is true for a write that lowers the approval burden, and for one
	// that the server cannot prove to keep it.
	Weaker bool
}

// Needed reports whether the write needs a fresh authentication.
func (s ownershipStep) Needed() bool {
	return len(s.Auto) > 0 || s.Enforced || s.Weaker
}

// ownershipCreateStep returns the step of a write that makes the rule next. A
// create adds a requirement, so only an auto entry needs the step.
func ownershipCreateStep(next OwnershipRule) ownershipStep {
	return ownershipStep{Auto: changedAuto(nil, next.When), Enforced: false, Weaker: false}
}

// ownershipChangeStep returns the step of a write that replaces stored with next.
func ownershipChangeStep(stored, next OwnershipRule) ownershipStep {
	return ownershipStep{
		Auto: changedAuto(stored.When, next.When), Enforced: enforced(stored) || enforced(next),
		Weaker: weakerOwnership(stored, next),
	}
}

// ownershipDeleteStep returns the step of the delete of stored. A delete drops
// the requirement of the rule.
func ownershipDeleteStep(stored OwnershipRule) ownershipStep {
	return ownershipStep{Auto: nil, Enforced: enforced(stored), Weaker: true}
}

// enforced reports whether r is not in evaluate mode. A mode that is not known
// counts as enforce (fail closed).
func enforced(r OwnershipRule) bool {
	return r.Mode != ModeEvaluate
}

// changedAuto returns the position of each auto entry of next that stored does
// not hold at the same position, after the same entries. The first entry that
// matches gives the result, so another entry before an auto entry changes which
// changes it covers.
//
// When it returns none, next gives auto to no change that stored does not give
// auto to. Each auto entry of next then follows the same entries as in stored.
func changedAuto(stored, next []OwnershipEntry) []int {
	var out []int

	for i, e := range next {
		if e.Result != ResultNever && (i >= len(stored) || !slices.Equal(stored[:i+1], next[:i+1])) {
			out = append(out, i)
		}
	}

	return out
}

// weakerOwnership reports whether next lowers the approval burden of stored, or
// may lower it. The entries are not part of it: changedAuto covers them.
//
// Another list of paths or of approvers is weaker in each direction. A glob that
// covers fewer files drops the requirement for some changes, and the server does
// not compute whether one list of globs covers another one. A new approver lets
// one more person or machine approve, and a removed approver no longer has a say.
func weakerOwnership(stored, next OwnershipRule) bool {
	return enforced(stored) && !enforced(next) ||
		next.Count < stored.Count ||
		windowOf(next.FreshAuth) > windowOf(stored.FreshAuth) ||
		!sameSet(stored.Paths, next.Paths) ||
		!sameApprovers(stored.Approvers, next.Approvers)
}

// windowOf returns the window of f in seconds. A rule with no window asks for
// nothing of its own, so it is longer than each window.
func windowOf(f FreshAuth) int {
	if !f.Set {
		return math.MaxInt
	}

	return f.Seconds
}

// sameApprovers compares the approvers by their stable IDs. An entry with no
// stable ID never equals another list.
func sameApprovers(a, b Approvers) bool {
	identified := func(x Approvers) bool {
		return len(x.GroupIDs) == len(x.Groups) && len(x.UserIDs) == len(x.Users)
	}

	return identified(a) && identified(b) && a.UnitOwners == b.UnitOwners &&
		sameSet(a.GroupIDs, b.GroupIDs) && sameSet(a.UserIDs, b.UserIDs) &&
		sameSet(a.MachineIDs, b.MachineIDs) && a.HumansOnly == b.HumansOnly
}

// sameSet reports whether a and b hold the same values, in any order.
func sameSet(a, b []string) bool {
	sorted := func(x []string) []string { return slices.Compact(slices.Sorted(slices.Values(x))) }

	return slices.Equal(sorted(a), sorted(b))
}
