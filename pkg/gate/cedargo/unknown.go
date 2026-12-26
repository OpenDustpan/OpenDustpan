package cedargo

import (
	"context"
	"fmt"
	"slices"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/cedar-policy/cedar-go/x/exp/eval"

	"opendustpan.org/opendustpan/pkg/gate"
)

// flagAvailable is the name of the flag of a group whose facts can be unknown.
const flagAvailable = "available"

// flagRead says whether a read of the flag of a group counts as a read of the group.
type flagRead int

const (
	flagIgnored flagRead = iota
	flagCounts
)

// NeededGroups implements gate.Engine.
func (e *Engine) NeededGroups(ctx context.Context, schema gate.Schema, p gate.Policy) ([]gate.Group, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("find the facts that a gate needs: %w", err)
	}

	ts, err := e.schemas.get(schema, e.accessActions)
	if err != nil {
		return nil, err
	}

	c, err := e.compile(ts, schema, &p)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", gate.ErrInvalid, err)
	}

	return slices.Clone(c.unknowable.needed), nil
}

// unknowableGroups holds the groups of facts that a server may not know, for one gate.
type unknowableGroups struct {
	// read holds the groups of which the gate reads a fact other than the flag, and
	// needed the groups without which it cannot match.
	read, needed []gate.Group
}

// unknowableGroupsOf returns the groups of p. xp is the parsed form of p. An access
// limit has none.
func unknowableGroupsOf(p *gate.Policy, xp *xast.Policy) (unknowableGroups, error) {
	if p.Kind != gate.PolicyGate {
		return unknowableGroups{read: nil, needed: nil}, nil
	}

	needed, err := groupsNeeded(p.Point, xp)

	return unknowableGroups{read: groupsRead(xp, flagIgnored), needed: needed}, err
}

// groupsRead returns the groups with a flag of which p reads a fact. It counts a read
// of the flag itself only when withFlag is true.
func groupsRead(p *xast.Policy, withFlag flagRead) []gate.Group {
	var out []gate.Group

	for _, c := range p.Conditions {
		xast.Inspect(xast.NewNode(c.Body), func(n xast.IsNode) bool {
			acc, ok := n.(xast.NodeTypeAccess)
			if !ok || (acc.Value == flagAvailable && withFlag == flagIgnored) {
				return true
			}

			if g, ok := contextGroup(acc.Arg); ok && g.HasAvailable() && !slices.Contains(out, g) {
				out = append(out, g)
			}

			return true
		})
	}

	slices.Sort(out)

	return out
}

// groupsNeeded returns the groups with a flag without which the gate p cannot match:
// no value of the other facts makes it match while the flag of the group is false.
func groupsNeeded(point gate.DecisionPoint, p *xast.Policy) ([]gate.Group, error) {
	// The zero facts have false in each flag and an empty value in each other fact, as
	// the service gives them for an unknown group.
	var zero gate.Facts

	zero.Schema.Subject = string(point)

	facts, err := record(&zero)
	if err != nil {
		return nil, err
	}

	var out []gate.Group

	for _, unknown := range groupsRead(p, flagCounts) {
		known := types.RecordMap{}
		for _, g := range gate.GroupsOf(point) {
			known[types.String(g)] = eval.Variable(types.String(g))
		}

		if v, ok := facts.Get(types.String(unknown)); ok {
			known[types.String(unknown)] = v
		}

		rest, keep := eval.PartialPolicy(eval.Env{
			Entities:  types.EntityMap{},
			Principal: eval.Variable("principal"), Action: types.NewEntityUID(typeAction, types.String(point)),
			Resource: eval.Variable("resource"), Context: types.NewRecord(known),
		}, p)
		if !keep || cannotMatch(rest) {
			out = append(out, unknown)
		}
	}

	return out, nil
}

// cannotMatch reports whether a clause of p stops each match. p is partly evaluated.
func cannotMatch(p *xast.Policy) bool {
	return slices.ContainsFunc(p.Conditions, func(c xast.ConditionType) bool {
		if c.Condition == xast.ConditionWhen {
			return neverTrue(c.Body)
		}

		return neverFalse(c.Body)
	})
}

// neverTrue reports whether n never gives true. It answers false when it cannot tell,
// and for a part that fails: such a gate ends in error and does not let the change pass
// as a gate that does not match.
func neverTrue(n xast.IsNode) bool {
	switch v := n.(type) {
	case xast.NodeValue:
		return v.Value != types.Value(types.True)
	case xast.NodeTypeNot:
		return neverFalse(v.Arg)
	case xast.NodeTypeAnd:
		return neverTrue(v.Left) || neverTrue(v.Right)
	case xast.NodeTypeOr:
		return neverTrue(v.Left) && neverTrue(v.Right)
	case xast.NodeTypeIfThenElse:
		return neverTrue(v.Then) && neverTrue(v.Else)
	default:
		return false
	}
}

// neverFalse reports whether n never gives false, with the rules of neverTrue.
func neverFalse(n xast.IsNode) bool {
	switch v := n.(type) {
	case xast.NodeValue:
		return v.Value != types.Value(types.False)
	case xast.NodeTypeNot:
		return neverTrue(v.Arg)
	case xast.NodeTypeAnd:
		return neverFalse(v.Left) && neverFalse(v.Right)
	case xast.NodeTypeOr:
		return neverFalse(v.Left) || neverFalse(v.Right)
	case xast.NodeTypeIfThenElse:
		return neverFalse(v.Then) && neverFalse(v.Else)
	default:
		return false
	}
}

// uncheckedOf returns the groups of each policy of cs that did not check them for the
// context ctx: the policy did not match, and the flag of the group is false.
func (cs *compiledSet) uncheckedOf(answer *gate.Answer, ctx types.Record) map[gate.PolicyID][]gate.Group {
	out := map[gate.PolicyID][]gate.Group{}

	for id, groups := range cs.unknowable {
		if slices.Contains(answer.Matched, id) {
			continue
		}

		unknown := slices.DeleteFunc(slices.Clone(groups), func(g gate.Group) bool { return available(ctx, g) })
		if len(unknown) > 0 {
			out[id] = unknown
		}
	}

	return out
}

// available reports whether the flag of the group g in ctx is true.
func available(ctx types.Record, g gate.Group) bool {
	v, ok := ctx.Get(types.String(g))
	if !ok {
		return false
	}

	rec, ok := v.(types.Record)
	if !ok {
		return false
	}

	flag, ok := rec.Get(flagAvailable)

	return ok && flag == types.Value(types.True)
}
