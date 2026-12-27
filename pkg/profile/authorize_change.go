package profile

import (
	"context"
	"errors"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// documentChange is the replacement of one document of a profile by another: by a
// save, or by the move of a tag.
type documentChange struct {
	p             Profile
	before, after *Document
	arrived       arrival
}

// authorizeChange checks the right to make the change c, and returns the flags that
// it sets or clears. A routing change needs profile:open, and a flag change needs
// profile:manage. A refusal of one of them writes an audit entry with the outcome
// denied. It refuses a login block with a flag that reads something outside its
// document with ErrInvalid, and that refusal writes an audit entry with the outcome
// failure. Each write that replaces a document calls it, so no write has its own rule.
func (s *Service) authorizeChange(ctx context.Context, a *Actor, c documentChange) ([]flagChange, error) {
	reads := readOnce(s.evaluator.Reads)
	routing := diffRouting(c.before, c.after, c.arrived, reads)
	flags := flagChanges(c.before, c.after, c.arrived, reads)

	var missing []identity.Action

	for _, need := range []struct {
		action  identity.Action
		changes []string
	}{{identity.ActionProfileManage, flags}, {identity.ActionProfileOpen, routing.changes}} {
		if len(need.changes) == 0 {
			continue
		}

		err := s.requireProfile(ctx, a, c.p.Namespace, c.p.ID, need.action)
		if err != nil && !errors.Is(err, identity.ErrDenied) {
			return nil, err
		}

		if err != nil {
			missing = append(missing, need.action)
		}
	}

	if len(missing) == 0 {
		if err := c.after.checkFlaggedInputs(reads); err != nil {
			e := s.entry(a, record{
				ns: c.p.Namespace, action: identity.ActionProfileWrite, id: c.p.ID, name: c.p.Name, rev: 0,
				kind: audit.KindChange, reason: "",
			})
			e.Outcome = audit.OutcomeFailure
			s.recordRefusal(ctx, e)

			return nil, err
		}

		return toggles(c.before, c.after), nil
	}

	var refusal error = &RoutingError{Changes: routing.changes, MissingIDs: routing.missingIDs}
	if missing[0] == identity.ActionProfileManage {
		refusal = &FlagError{Changes: flags}
	}

	return nil, s.refuse(ctx, a, c.p, missing, refusal)
}

// flagEntries returns one audit entry for each flag that a change sets or clears.
// e is the entry of the change.
func flagEntries(e *audit.Entry, flags []flagChange) []audit.Entry {
	out := make([]audit.Entry, 0, len(flags))

	for _, f := range flags {
		word := map[bool]string{false: "false", true: "true"}
		old := word[!f.on]

		one := *e
		one.Action = string(identity.ActionProfileManage)
		one.Changes = []audit.Change{
			e.Changes[0],
			{Key: "entry", Old: nil, New: f.id, Layer: "", TakesEffect: ""},
			{Key: strings.TrimPrefix(f.flag, "$"), Old: &old, New: word[f.on], Layer: "", TakesEffect: ""},
		}

		out = append(out, one)
	}

	return out
}
