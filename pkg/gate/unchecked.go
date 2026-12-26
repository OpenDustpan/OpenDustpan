package gate

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// subjectOf returns the words for what the facts of g describe, for a text that a
// person reads.
func subjectOf(g Group) string {
	words := map[Group]string{
		GroupChange: "the changed inputs", GroupPlan: "the plan", GroupCost: "the cost", GroupBudget: "the budget",
		GroupDrift: "the drift", GroupResourcePolicy: "the resource policy reports", GroupQuota: "the quota",
		GroupDependents: "the dependent stacks and workspaces", GroupPaths: "the changed paths",
		GroupState: "the state",
	}

	if w, ok := words[g]; ok {
		return w
	}

	return "facts of another version"
}

// subjectsOf returns the words for each group, in one text.
func subjectsOf(groups []Group) string {
	words := make([]string, 0, len(groups))
	for _, g := range groups {
		words = append(words, subjectOf(g))
	}

	slices.Sort(words)

	return strings.Join(slices.Compact(words), " and ")
}

// uncheckedNote returns the note of a gate that did not match and could not check the
// facts of groups. It holds fixed words only, so an engine cannot put text into it.
func uncheckedNote(groups []Group) string {
	if len(groups) == 0 {
		return ""
	}

	return "The gate did not check " + subjectsOf(groups) + ", because the server does not know these facts."
}

// GateWarnings returns what the author of the gate g must know when it is stored:
// each group of facts without which a deny or an approval gate cannot match. It
// returns the errors of the check of the gate. A server with no engine gives
// ErrUnavailable.
func (s *ConfigService) GateWarnings(ctx context.Context, g Gate) ([]string, error) {
	if s.engine == nil {
		return nil, fmt.Errorf("%w: this server has no policy engine to check %s", ErrUnavailable, g.PolicyID())
	}

	if g.Outcome == OutcomeWarn {
		return nil, nil
	}

	// Defense in depth: a save makes the same checks. They stay here and do not rely on
	// the save, so that no caller gives the engine a text or a schema of any size.
	if err := validateGate(g); err != nil {
		return nil, err
	}

	named := namedPathSets(g.Condition, g.Unless)
	if len(named) > MaxPathSetsPerScope {
		return nil, fmt.Errorf("%w: the gate names %d path sets, above %d", ErrLimit, len(named), MaxPathSetsPerScope)
	}

	groups, err := s.engine.NeededGroups(ctx, Schema{Version: saveSchema(&g), PathSets: named}, gatePolicy(&g))
	if err != nil {
		return nil, fmt.Errorf("facts that %s needs: %w", g.PolicyID(), err)
	}

	out := make([]string, 0, len(groups))
	for _, group := range groups {
		out = append(out, fmt.Sprintf(
			"This gate cannot match while the server does not know %s. A change then passes the gate. "+
				"To hold such a change, make the gate match when context.%s.available is false.",
			subjectOf(group), group,
		))
	}

	return out, nil
}
