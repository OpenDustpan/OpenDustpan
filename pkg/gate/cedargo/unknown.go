package cedargo

import (
	"context"
	"fmt"
	"slices"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/cedar-policy/cedar-go/x/exp/eval"

	"opendustpan.org/opendustpan/pkg/gate"
)

// flagAvailable is the name of the flag of a group whose facts can be unknown.
const flagAvailable = "available"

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

	return groupsNeeded(p.Point, c)
}

// groupsRead returns the groups with a flag of which p reads the flag or another fact.
func groupsRead(p *xast.Policy) []gate.Group {
	var out []gate.Group

	for _, c := range p.Conditions {
		xast.Inspect(xast.NewNode(c.Body), func(n xast.IsNode) bool {
			acc, ok := n.(xast.NodeTypeAccess)
			if !ok {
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
func groupsNeeded(point gate.DecisionPoint, c *compiled) ([]gate.Group, error) {
	// The zero facts have false in each flag and an empty value in each other fact, as
	// the service gives them for an unknown group.
	var zero gate.Facts

	zero.Schema.Subject = string(point)

	facts, err := record(&zero)
	if err != nil {
		return nil, err
	}

	var out []gate.Group

	for _, unknown := range c.unknowable {
		known := types.RecordMap{}
		for _, g := range gate.GroupsOf(point) {
			known[types.String(g)] = eval.Variable(types.String(g))
		}

		if v, ok := facts.Get(types.String(unknown)); ok {
			known[types.String(unknown)] = v
		}

		if !canMatch(c.parsed, eval.Env{
			Entities:  types.EntityMap{},
			Principal: eval.Variable("principal"), Action: types.NewEntityUID(typeAction, types.String(point)),
			Resource: eval.Variable("resource"), Context: types.NewRecord(known),
		}) {
			out = append(out, unknown)
		}
	}

	return out, nil
}

// canMatch reports whether p can match in env, in which some values are variables. It
// answers true when it cannot tell.
func canMatch(p *xast.Policy, env eval.Env) bool {
	rest, keep := eval.PartialPolicy(env, p)

	return keep && !cannotMatch(rest)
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
		return (neverTrue(v.If) || neverTrue(v.Then)) && (neverFalse(v.If) || neverTrue(v.Else))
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
		return (neverTrue(v.If) || neverFalse(v.Then)) && (neverFalse(v.If) || neverFalse(v.Else))
	default:
		return false
	}
}

// uncheckedOf returns the unknown groups of each policy of cs that did not match, and
// that can match when these groups have other values. A policy that another fact stops
// is not in the result.
func (cs *compiledSet) uncheckedOf(
	answer *gate.Answer, creq *cedar.Request, entities types.EntityMap,
) map[gate.PolicyID][]gate.Group {
	out := map[gate.PolicyID][]gate.Group{}

	for id, c := range cs.unknowable {
		if slices.Contains(answer.Matched, id) {
			continue
		}

		unknown := slices.DeleteFunc(slices.Clone(c.unknowable), func(g gate.Group) bool {
			return available(creq.Context, g)
		})
		if len(unknown) == 0 {
			continue
		}

		open := creq.Context.Map()
		for _, g := range unknown {
			open[types.String(g)] = eval.Variable(types.String(g))
		}

		if canMatch(c.parsed, eval.Env{
			Entities: entities, Principal: creq.Principal, Action: creq.Action, Resource: creq.Resource,
			Context: types.NewRecord(open),
		}) {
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
