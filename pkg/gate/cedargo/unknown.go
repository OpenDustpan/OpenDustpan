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

	return groupsNeeded(schema, p.Point, c)
}

// groupsRead returns the groups with a flag that p names, also as a whole group.
func groupsRead(p *xast.Policy) []gate.Group {
	var out []gate.Group

	for _, c := range p.Conditions {
		xast.Inspect(xast.NewNode(c.Body), func(n xast.IsNode) bool {
			if g, ok := readGroup(n); ok && g.HasAvailable() && !slices.Contains(out, g) {
				out = append(out, g)
			}

			return true
		})
	}

	slices.Sort(out)

	return out
}

// readGroup also recognizes a whole group in a partially evaluated if. Cedar
// can replace context in context.plan with the record of facts. Count only the
// field being read, and only if it still holds the variable set by openGroups.
func readGroup(n xast.IsNode) (gate.Group, bool) {
	if g, ok := contextGroup(n); ok {
		return g, true
	}

	acc, ok := n.(xast.NodeTypeAccess)
	if !ok {
		return "", false
	}

	value, ok := acc.Arg.(xast.NodeValue)
	if !ok {
		return "", false
	}

	facts, ok := value.Value.(types.Record)
	if !ok {
		return "", false
	}

	field, ok := facts.Get(acc.Value)
	if !ok {
		return "", false
	}

	name, ok := eval.ToVariable(field)

	return gate.Group(name), ok && name == acc.Value
}

// groupsNeeded returns the groups with a flag without which the gate p cannot match:
// no value of the other facts makes it match while the flag of the group is false.
func groupsNeeded(schema gate.Schema, point gate.DecisionPoint, c *compiled) ([]gate.Group, error) {
	// The zero facts have false in each flag and an empty value in each other fact, as
	// the service gives them for an unknown group. Each path set of the schema is false.
	var zero gate.Facts

	zero.Schema.Subject = string(point)
	zero.Paths.Touches, zero.Paths.Only = map[gate.ID]bool{}, map[gate.ID]bool{}

	for _, id := range schema.PathSets {
		zero.Paths.Touches[id], zero.Paths.Only[id] = false, false
	}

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

	return keep && (rest == nil || !cannotMatch(rest))
}

// cannotMatch reports whether a clause of p stops each match. p is partly evaluated.
func cannotMatch(p *xast.Policy) bool {
	return slices.ContainsFunc(p.Conditions, func(c xast.ConditionType) bool {
		can := outcomesOf(c.Body)

		if c.Condition == xast.ConditionWhen {
			return !can.beTrue
		}

		return !can.beFalse
	})
}

// outcomes says which values a node can have. A node that can have neither fails.
type outcomes struct{ beTrue, beFalse bool }

// outcomesOf returns the outcomes of n. Both are true when it cannot tell, and for a
// part that fails: such a gate ends in error and does not let the change pass as a gate
// that does not match.
//
// It visits each node one time and gives both answers together. Two functions, one for
// each answer, would visit the condition of an if two times at each level, so a small
// gate with nested ifs would never end.
func outcomesOf(n xast.IsNode) outcomes {
	switch v := n.(type) {
	case xast.NodeValue:
		return outcomes{beTrue: v.Value == types.Value(types.True), beFalse: v.Value == types.Value(types.False)}
	case xast.NodeTypeNot:
		return outcomesOf(v.Arg).not()
	case xast.NodeTypeAnd:
		return outcomesOf(v.Left).and(outcomesOf(v.Right))
	case xast.NodeTypeOr:
		// a || b is !(!a && !b).
		return outcomesOf(v.Left).not().and(outcomesOf(v.Right).not()).not()
	case xast.NodeTypeIfThenElse:
		return outcomesOf(v.If).choose(outcomesOf(v.Then), outcomesOf(v.Else))
	default:
		return outcomes{beTrue: true, beFalse: true}
	}
}

func (o outcomes) not() outcomes { return outcomes{beTrue: o.beFalse, beFalse: o.beTrue} }

func (o outcomes) and(p outcomes) outcomes {
	return outcomes{beTrue: o.beTrue && p.beTrue, beFalse: o.beFalse || p.beFalse}
}

// choose returns the outcomes of an if with the condition o.
func (o outcomes) choose(then, other outcomes) outcomes {
	return outcomes{
		beTrue:  (o.beTrue && then.beTrue) || (o.beFalse && other.beTrue),
		beFalse: (o.beTrue && then.beFalse) || (o.beFalse && other.beFalse),
	}
}

// uncheckedOf returns the unknown groups of each policy of cs that did not match, and
// that can match when these groups have other values. A policy that another fact stops
// is not in the result. It stops between two policies when ctx ends.
func (cs *compiledSet) uncheckedOf(
	ctx context.Context, answer *gate.Answer, creq *cedar.Request, entities types.EntityMap,
) (map[gate.PolicyID][]gate.Group, error) {
	out := map[gate.PolicyID][]gate.Group{}

	for id, c := range cs.unknowable {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("find the facts that a gate did not check: %w", err)
		}

		if slices.Contains(answer.Matched, id) {
			continue
		}

		unknown := slices.DeleteFunc(slices.Clone(c.unknowable), func(g gate.Group) bool {
			return available(creq.Context, g)
		})

		if groups := openGroups(c.parsed, creq, entities, unknown); len(groups) > 0 {
			out[id] = groups
		}
	}

	return out, nil
}

// openGroups returns the groups of unknown on which a match of p still depends when each
// other fact has its value in creq. It returns none when p cannot match, and all of
// unknown when it cannot tell.
func openGroups(
	p *xast.Policy, creq *cedar.Request, entities types.EntityMap, unknown []gate.Group,
) []gate.Group {
	if len(unknown) == 0 {
		return nil
	}

	facts := creq.Context.Map()
	for _, g := range unknown {
		facts[types.String(g)] = eval.Variable(types.String(g))
	}

	rest, keep := eval.PartialPolicy(eval.Env{
		Entities: entities, Principal: creq.Principal, Action: creq.Action, Resource: creq.Resource,
		Context: types.NewRecord(facts),
	}, p)
	if keep && rest == nil {
		return unknown
	}

	if !keep || cannotMatch(rest) {
		return nil
	}

	// The partial evaluation removes each part that a known fact decides, so a group that
	// is only in such a part is not in rest. It can keep a known group next to an unknown
	// one, and the note must not name that.
	return slices.DeleteFunc(groupsRead(rest), func(g gate.Group) bool { return !slices.Contains(unknown, g) })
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
