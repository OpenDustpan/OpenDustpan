package cedargo

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/ast"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"

	"opendustpan.org/opendustpan/pkg/gate"
)

// contextVariable is the name of the variable that holds the facts.
const contextVariable = "context"

// clauseTemplates parse one clause of a gate. The text of a gate is only
// a parse input: the engine builds the policy from the parsed expressions.
const (
	whenTemplate   = "permit (principal, action, resource) when {\n%s\n};"
	unlessTemplate = "permit (principal, action, resource) unless {\n%s\n};"
)

// errPolicy is the cause of a refused policy. Check and Evaluate give its
// text as the message of a diagnostic.
var errPolicy = errors.New("policy refused")

// compiled is one policy that passed each check of one schema.
type compiled struct {
	policy           *cedar.Policy
	stateIndependent bool
	// parsed is the policy for a partial evaluation, and unknowable holds the groups
	// with a flag that it reads. An access limit reads none.
	parsed     *xast.Policy
	unknowable []gate.Group
}

// build returns the Cedar policy of p, checked against ts. It returns an
// error that wraps errPolicy for a policy that the engine refuses.
func build(ts *typedSchema, p *gate.Policy) (*compiled, error) {
	var (
		xp  *xast.Policy
		err error
	)

	switch p.Kind {
	case gate.PolicyGate:
		xp, err = buildGate(ts, p)
	case gate.PolicyLimit:
		xp, err = buildLimit(ts, p)
	default:
		err = fmt.Errorf("%w: the policy kind %q is not known", errPolicy, p.Kind)
	}

	if err != nil {
		return nil, err
	}

	if xp == nil {
		return nil, fmt.Errorf("%w: the policy has no parsed form", errPolicy)
	}

	if err := checkReads(xp); err != nil {
		return nil, err
	}

	if err := ts.validator.Policy(p.ID.String(), xp); err != nil {
		return nil, fmt.Errorf("%w: %w", errPolicy, err)
	}

	return &compiled{
		parsed: xp, unknowable: groupsRead(xp),
		policy:           cedar.NewPolicyFromAST(toRoot(xp)),
		stateIndependent: p.Kind == gate.PolicyGate && p.Point == gate.PointStateWrite && independentOfState(xp),
	}, nil
}

// independentOfState checks both clauses, including branches that short-circuit.
// Stop at a read of the flag or of another group. A use of the whole context
// or state record can read the contents indirectly.
//
// Defense in depth: checkWholeContext refuses a gate with the whole context
// before this. The check here stays and does not rely on it, so that such a gate
// never counts as independent of the state.
func independentOfState(p *xast.Policy) bool {
	independent := true
	visit := func(n xast.IsNode) bool {
		if group, ok := contextGroup(n); ok {
			independent = independent && group != gate.GroupState
			return false
		}
		if a, ok := n.(xast.NodeTypeAccess); ok && a.Value == "available" {
			if group, ok := contextGroup(a.Arg); ok && group == gate.GroupState {
				return false
			}
		}
		if v, ok := n.(xast.NodeTypeVariable); ok && v.Name == contextVariable {
			independent = false
		}
		return independent
	}
	for _, c := range p.Conditions {
		xast.Inspect(xast.NewNode(c.Body), visit)
	}
	return independent
}

// buildGate builds the permit policy of a gate with the action pinned to
// its decision point.
func buildGate(ts *typedSchema, p *gate.Policy) (*xast.Policy, error) {
	if ts.access {
		return nil, fmt.Errorf("%w: a gate is not part of the access schema", errPolicy)
	}

	if p.Point != ts.point {
		return nil, fmt.Errorf("%w: the gate is at %q and the schema is of %q", errPolicy, p.Point, ts.point)
	}

	if p.Text != "" {
		return nil, fmt.Errorf("%w: a gate has a condition and an unless, never a text", errPolicy)
	}

	when, err := clauseBody(whenTemplate, p.Condition, xast.ConditionWhen)
	if err != nil {
		return nil, err
	}

	xp := xast.Permit().
		ActionEq(types.NewEntityUID(typeAction, types.String(p.Point))).
		When(when)

	if strings.TrimSpace(p.Unless) != "" {
		unless, err := clauseBody(unlessTemplate, p.Unless, xast.ConditionUnless)
		if err != nil {
			return nil, err
		}

		xp.Unless(unless)
	}

	if err := checkWholeContext(xp); err != nil {
		return nil, err
	}

	if err := checkNoAction(xp); err != nil {
		return nil, err
	}

	if p.Point == gate.PointStateWrite {
		if err := checkImportKind(xp); err != nil {
			return nil, err
		}
	}

	return xp, nil
}

// clauseBody parses expr as one Cedar expression and returns it. An empty
// expr is true. It refuses an expr that closes its clause: a second policy,
// or a second clause, is no single expression.
func clauseBody(template, expr string, kind xast.Condition) (xast.Node, error) {
	if strings.TrimSpace(expr) == "" {
		expr = "true"
	}

	policies, err := parseAll(fmt.Sprintf(template, expr))
	if err != nil {
		return xast.Node{}, fmt.Errorf("%w: %s", errPolicy, userPositions(err))
	}

	if len(policies) != 1 {
		return xast.Node{}, fmt.Errorf(
			"%w: the text holds %d policies, and a gate holds one", errPolicy, len(policies),
		)
	}

	conds := policies[0].Conditions
	if len(conds) != 1 || conds[0].Condition != kind {
		return xast.Node{}, fmt.Errorf("%w: the text is not one Cedar expression", errPolicy)
	}

	return xast.NewNode(conds[0].Body), nil
}

// positionPattern matches the position that the Cedar parser gives in an
// error: "<input>:line:column".
var positionPattern = regexp.MustCompile(`<input>:(\d+):(\d+)`)

// userPositions returns the text of a parse error with each position moved
// to the text of the author. The template puts the text of the author on
// the second line, so the line is one less. A position on the first line
// is in the template and stays as it is.
func userPositions(err error) string {
	msg := strings.TrimPrefix(err.Error(), errPolicy.Error()+": ")

	return positionPattern.ReplaceAllStringFunc(msg, func(m string) string {
		parts := positionPattern.FindStringSubmatch(m)

		line, convErr := strconv.Atoi(parts[1])
		if convErr != nil || line < 2 {
			return m
		}

		return "<input>:" + strconv.Itoa(line-1) + ":" + parts[2]
	})
}

// buildLimit parses the text of an access limit. It refuses a text that
// holds more than one policy, and a policy with the effect permit.
func buildLimit(ts *typedSchema, p *gate.Policy) (*xast.Policy, error) {
	if !ts.access {
		return nil, fmt.Errorf("%w: an access limit is part of the access schema", errPolicy)
	}

	if p.Condition != "" || p.Unless != "" {
		return nil, fmt.Errorf("%w: an access limit has a text, never a condition or an unless", errPolicy)
	}

	policies, err := parseAll(p.Text)
	if err != nil {
		return nil, err
	}

	if len(policies) != 1 {
		return nil, fmt.Errorf(
			"%w: the text holds %d policies, and an access limit holds one",
			errPolicy,
			len(policies),
		)
	}

	if policies[0].Effect != xast.EffectForbid {
		return nil, fmt.Errorf("%w: an access limit has the effect forbid", errPolicy)
	}

	if err := checkWholeContext(policies[0]); err != nil {
		return nil, err
	}

	return policies[0], nil
}

// parseAll parses text as a Cedar policy set and returns the policies in
// the order of the text.
func parseAll(text string) ([]*xast.Policy, error) {
	set, err := cedar.NewPolicySetFromBytes("", []byte(text))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPolicy, err)
	}

	var out []*xast.Policy

	for _, p := range set.All() {
		out = append(out, (*xast.Policy)(p.AST()))
	}

	return out, nil
}

// checkNoAction refuses a policy that reads the variable action. The
// engine pins the action of a gate, so a condition never names it.
func checkNoAction(p *xast.Policy) error {
	var found bool

	forEachNode(p, func(n xast.IsNode) {
		if v, ok := n.(xast.NodeTypeVariable); ok && v.Name == "action" {
			found = true
		}
	})

	if found {
		return fmt.Errorf("%w: a condition never names action, because the engine pins it", errPolicy)
	}

	return nil
}

// forEachNode calls fn for each node of each condition of p.
func forEachNode(p *xast.Policy, fn func(xast.IsNode)) {
	for _, c := range p.Conditions {
		xast.Inspect(xast.NewNode(c.Body), func(n xast.IsNode) bool {
			fn(n)

			return true
		})
	}
}

// checkReads refuses the has operator, and a read of a field of a group
// with the flag available that the flag does not guard on the evaluated
// branch. It checks each clause on its own: a flag in the other clause does
// not guard a read.
func checkReads(p *xast.Policy) error {
	for _, c := range p.Conditions {
		if err := checkClauseReads(c.Body); err != nil {
			return err
		}

		if err := checkPathSetReads(xast.NewNode(c.Body)); err != nil {
			return err
		}
	}

	return nil
}

// checkWholeContext requires gates and access limits to name a fact or group
// directly after context. A record, set, comparison or conditional can hide
// reads from the checks of individual fields.
func checkWholeContext(p *xast.Policy) error {
	contexts, named := 0, 0

	forEachNode(p, func(n xast.IsNode) {
		if v, ok := n.(xast.NodeTypeVariable); ok && v.Name == contextVariable {
			contexts++
		}

		if _, ok := contextGroup(n); ok {
			named++
		}
	})

	// Each named fact holds one context, so a greater count is a context with no name.
	if contexts > named {
		return fmt.Errorf(
			"%w: name one fact or group directly after context, for example context.principal", errPolicy,
		)
	}

	return nil
}

// checkClauseReads applies the rules of checkReads to one clause. It refuses
// has on an attribute of the schema, and it requires the flag available of a
// group to guard each read of another field of that group on the branch that
// evaluates the read. The guard follows short-circuit and, or, if and not. A
// flag in another branch or in another clause does not count. So an
// unavailable value cannot make a negative membership test pass.
func checkClauseReads(body xast.IsNode) error {
	var hasUsed bool

	xast.Inspect(xast.NewNode(body), func(n xast.IsNode) bool {
		if _, ok := n.(xast.NodeTypeHas); ok {
			hasUsed = true
		}

		return true
	})

	if hasUsed {
		return fmt.Errorf(
			"%w: has on an attribute of the schema is refused; read the flag available of its group",
			errPolicy,
		)
	}

	if g, ok := unguardedGroup(body); ok {
		return fmt.Errorf(
			"%w: each clause that reads context.%s must guard the read with context.%s.available "+
				"on the branch that evaluates it",
			errPolicy, g, g,
		)
	}

	return nil
}

// unguardedGroup returns the first group with a flag that this clause reads
// without its flag on the evaluated branch.
func unguardedGroup(body xast.IsNode) (gate.Group, bool) {
	var bad gate.Group

	walkClause(body, nil, func(n xast.IsNode, path []guard) {
		if bad != "" {
			return
		}

		if g, ok := unguardedRead(n, path); ok {
			bad = g
		}
	})

	return bad, bad != ""
}

// unguardedRead returns the group g when n reads g without its flag on path.
func unguardedRead(n xast.IsNode, path []guard) (gate.Group, bool) {
	acc, isAccess := n.(xast.NodeTypeAccess)
	if !isAccess {
		return "", false
	}

	// context.g is the whole group. context.g.field reads one field of it.
	if g, isGroup := contextGroup(acc); isGroup {
		return g, g.HasAvailable() && !guardedBy(path, g)
	}

	g, isGroup := contextGroup(acc.Arg)
	if !isGroup || !g.HasAvailable() || string(acc.Value) == flagAvailable {
		return "", false
	}

	return g, !guardedBy(path, g)
}

// guard is one truth value that a short-circuit, if or negation branch needs
// for the node inside it to be evaluated.
type guard struct {
	node xast.IsNode
	want bool
}

// walkClause visits every node of one clause with the branch guards that hold
// when the node is evaluated. A node that a && reaches is evaluated only when
// the left side is true; a node that a || reaches only when the left side is
// false; each branch of an if only when its condition has its value. A not
// changes the result of the expression, not whether its inside is evaluated.
func walkClause(n xast.IsNode, path []guard, visit func(xast.IsNode, []guard)) {
	if n == nil {
		return
	}

	visit(n, path)

	switch v := n.(type) {
	case xast.NodeTypeIfThenElse:
		walkClause(v.If, path, visit)
		walkClause(v.Then, withGuard(path, v.If, true), visit)
		walkClause(v.Else, withGuard(path, v.If, false), visit)
	case xast.NodeTypeAnd:
		walkClause(v.Left, path, visit)
		walkClause(v.Right, withGuard(path, v.Left, true), visit)
	case xast.NodeTypeOr:
		walkClause(v.Left, path, visit)
		walkClause(v.Right, withGuard(path, v.Left, false), visit)
	case xast.NodeTypeNot:
		walkClause(v.Arg, path, visit)
	case xast.NodeTypeAccess:
		// A direct field access of a group is checked above. Its base
		// context.g is not a separate read.
		if _, ok := contextGroup(v.Arg); ok {
			return
		}

		walkClause(v.Arg, path, visit)
	default:
		for _, child := range directChildren(n) {
			walkClause(child, path, visit)
		}
	}
}

// withGuard returns a copy of path with one more guard.
func withGuard(path []guard, node xast.IsNode, want bool) []guard {
	out := make([]guard, len(path)+1)
	copy(out, path)
	out[len(path)] = guard{node: node, want: want}

	return out
}

// directChildren returns the direct child nodes of n.
func directChildren(n xast.IsNode) []xast.IsNode {
	var out []xast.IsNode

	first := true

	xast.Inspect(xast.NewNode(n), func(child xast.IsNode) bool {
		if first {
			first = false

			return true
		}

		out = append(out, child)

		return false
	})

	return out
}

// guardedBy reports whether path requires g.available to be true on every way
// that reaches the read. Under the assumption g.available is false, a guard
// that is forced to the opposite of the value its branch needs can never hold,
// so that path does not reach the read.
func guardedBy(path []guard, g gate.Group) bool {
	for _, guard := range path {
		got := evalWhenUnavailable(guard.node, g)
		if guard.want && got == triFalse || !guard.want && got == triTrue {
			return true
		}
	}

	return false
}

// tri is the value of a boolean expression when g.available is false: true,
// false or unknown for a value of another fact.
type tri int

const (
	triFalse tri = iota
	triTrue
	triUnknown
)

func (t tri) not() tri {
	if t == triFalse {
		return triTrue
	}

	if t == triTrue {
		return triFalse
	}

	return triUnknown
}

func (t tri) and(other tri) tri {
	if t == triFalse || other == triFalse {
		return triFalse
	}

	if t == triTrue && other == triTrue {
		return triTrue
	}

	return triUnknown
}

func (t tri) or(other tri) tri {
	if t == triTrue || other == triTrue {
		return triTrue
	}

	if t == triFalse && other == triFalse {
		return triFalse
	}

	return triUnknown
}

// evalWhenUnavailable evaluates n when g.available is false and every other
// fact is unknown. It returns triUnknown when the value depends on another
// fact.
func evalWhenUnavailable(n xast.IsNode, g gate.Group) tri {
	if value, ok := n.(xast.NodeValue); ok {
		return boolValue(value.Value)
	}

	if not, ok := n.(xast.NodeTypeNot); ok {
		return evalWhenUnavailable(not.Arg, g).not()
	}

	if and, ok := n.(xast.NodeTypeAnd); ok {
		return evalWhenUnavailable(and.Left, g).and(evalWhenUnavailable(and.Right, g))
	}

	if or, ok := n.(xast.NodeTypeOr); ok {
		return evalWhenUnavailable(or.Left, g).or(evalWhenUnavailable(or.Right, g))
	}

	if branch, ok := n.(xast.NodeTypeIfThenElse); ok {
		return evalIfUnavailable(branch, g)
	}

	if eq, ok := n.(xast.NodeTypeEquals); ok {
		return evalEquals(eq.Left, eq.Right, g)
	}

	if ne, ok := n.(xast.NodeTypeNotEquals); ok {
		return evalEquals(ne.Left, ne.Right, g).not()
	}

	if acc, ok := n.(xast.NodeTypeAccess); ok {
		if group, ok := contextGroup(acc.Arg); ok && group == g && string(acc.Value) == flagAvailable {
			return triFalse
		}
	}

	return triUnknown
}

// boolValue returns the tri value of a Cedar value when it is a boolean.
func boolValue(v types.Value) tri {
	switch v {
	case types.Value(types.True):
		return triTrue
	case types.Value(types.False):
		return triFalse
	default:
		return triUnknown
	}
}

// evalIfUnavailable evaluates an if when g.available is false.
func evalIfUnavailable(branch xast.NodeTypeIfThenElse, g gate.Group) tri {
	cond := evalWhenUnavailable(branch.If, g)

	switch cond {
	case triTrue:
		return evalWhenUnavailable(branch.Then, g)
	case triFalse:
		return evalWhenUnavailable(branch.Else, g)
	case triUnknown:
		then, other := evalWhenUnavailable(branch.Then, g), evalWhenUnavailable(branch.Else, g)
		if then == other {
			return then
		}

		return triUnknown
	default:
		return triUnknown
	}
}

// evalEquals evaluates left == right.
func evalEquals(left, right xast.IsNode, g gate.Group) tri {
	l, r := evalWhenUnavailable(left, g), evalWhenUnavailable(right, g)
	if l == triUnknown || r == triUnknown {
		return triUnknown
	}

	if l == r {
		return triTrue
	}

	return triFalse
}

// checkPathSetReads refuses a clause that uses touches or only as a whole
// record, or context.paths with no field after it, which gives them another name.
// The clause would read each path set and name none, so the server could not say
// which path sets the gate depends on.
func checkPathSetReads(body xast.Node) error {
	groups, fields, records, named := 0, 0, 0, 0

	xast.Inspect(body, func(n xast.IsNode) bool {
		acc, ok := n.(xast.NodeTypeAccess)
		if !ok {
			return true
		}

		if g, ok := contextGroup(acc); ok && g == gate.GroupPaths {
			groups++
		} else if g, ok := contextGroup(acc.Arg); ok && g == gate.GroupPaths {
			fields++
		}

		if isPathSetRecord(acc) {
			records++
		} else if isPathSetRecord(acc.Arg) {
			named++
		}

		return true
	})

	if groups > fields {
		return fmt.Errorf("%w: write the name of a field directly after context.paths", errPolicy)
	}

	if records > named {
		return fmt.Errorf("%w: context.paths.touches and context.paths.only need the ID of a path set", errPolicy)
	}

	return nil
}

// isPathSetRecord reports whether n is context.paths.touches or
// context.paths.only.
func isPathSetRecord(n xast.IsNode) bool {
	acc, ok := n.(xast.NodeTypeAccess)
	if !ok || acc.Value != "touches" && acc.Value != "only" {
		return false
	}

	group, ok := contextGroup(acc.Arg)

	return ok && group == gate.GroupPaths
}

// contextGroup reports the group g when n is context.g.
func contextGroup(n xast.IsNode) (gate.Group, bool) {
	acc, ok := n.(xast.NodeTypeAccess)
	if !ok {
		return "", false
	}

	v, ok := acc.Arg.(xast.NodeTypeVariable)
	if !ok || v.Name != contextVariable {
		return "", false
	}

	return gate.Group(acc.Value), true
}

// toRoot converts a policy of the builder to the policy type of the root
// package of cedar-go.
func toRoot(p *xast.Policy) *ast.Policy {
	return (*ast.Policy)(p)
}
