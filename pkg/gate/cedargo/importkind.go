package cedargo

import (
	"fmt"
	"slices"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"

	"opendustpan.org/opendustpan/pkg/gate"
)

// checkImportKind refuses a gate at state.write that compares the operation
// kind with "import". No write has that kind there, so such a gate would never
// do what its text says: the Pulumi CLI creates the update of `pulumi import`
// as it creates the one of `pulumi up`, and both have the kind apply.
func checkImportKind(p *xast.Policy) error {
	found := false

	forEachNode(p, func(n xast.IsNode) {
		if like, ok := n.(xast.NodeTypeLike); ok {
			found = found || (carries(like.Arg, isOperationKind) && matchesOnlyImport(like.Value))

			return
		}

		sides, ok := comparison(n)
		found = found || ok &&
			(carries(sides.Left, isOperationKind) && carries(sides.Right, isImportText) ||
				carries(sides.Right, isOperationKind) && carries(sides.Left, isImportText))
	})

	if !found {
		return nil
	}

	return fmt.Errorf(
		"%w: no write at %s has the operation kind %q; `pulumi import` has the kind %q, so test for %q",
		errPolicy, gate.PointStateWrite, gate.OperationImport, gate.OperationApply, gate.OperationApply,
	)
}

// comparison returns the two sides of n when n compares values.
func comparison(n xast.IsNode) (xast.BinaryNode, bool) {
	switch n := n.(type) {
	case xast.NodeTypeEquals:
		return n.BinaryNode, true
	case xast.NodeTypeNotEquals:
		return n.BinaryNode, true
	case xast.NodeTypeContains:
		return n.BinaryNode, true
	case xast.NodeTypeContainsAll:
		return n.BinaryNode, true
	case xast.NodeTypeContainsAny:
		return n.BinaryNode, true
	default:
		return xast.BinaryNode{Left: nil, Right: nil}, false
	}
}

// carries reports whether match holds for n or for a value that n gives: a
// member of a set or a record, or a branch of an if. It does not look into a
// comparison, because the result of one is true or false and never a kind.
func carries(n xast.IsNode, match func(xast.IsNode) bool) bool {
	return slices.ContainsFunc(values(n), func(v xast.IsNode) bool {
		if match(v) {
			return true
		}

		switch v := v.(type) {
		case xast.NodeTypeSet:
			return slices.ContainsFunc(v.Elements, func(e xast.IsNode) bool { return carries(e, match) })
		case xast.NodeTypeRecord:
			return slices.ContainsFunc(
				v.Elements,
				func(e xast.RecordElementNode) bool { return carries(e.Value, match) },
			)
		default:
			return false
		}
	})
}

// values returns the expressions that n can give the value of: each branch of
// an if, and the member that an access takes from a record in the text. So
// {"k": context.operation.kind}.k gives context.operation.kind.
func values(n xast.IsNode) []xast.IsNode {
	switch n := n.(type) {
	case xast.NodeTypeIfThenElse:
		return slices.Concat(values(n.Then), values(n.Else))
	case xast.NodeTypeAccess:
		var out []xast.IsNode

		for _, arg := range values(n.Arg) {
			out = append(out, member(arg, n)...)
		}

		return out
	default:
		return []xast.IsNode{n}
	}
}

// member returns the expressions that the access acc can give when its argument
// is arg.
func member(arg xast.IsNode, acc xast.NodeTypeAccess) []xast.IsNode {
	rec, ok := arg.(xast.NodeTypeRecord)
	if !ok {
		acc.Arg = arg

		return []xast.IsNode{acc}
	}

	var out []xast.IsNode

	for _, e := range rec.Elements {
		if e.Key == acc.Value {
			out = append(out, values(e.Value)...)
		}
	}

	return out
}

// isOperationKind reports whether n is context.operation.kind, or the whole
// group, which holds the kind.
func isOperationKind(n xast.IsNode) bool {
	if g, ok := contextGroup(n); ok {
		return g == gate.GroupOperation
	}

	acc, ok := n.(xast.NodeTypeAccess)
	if !ok || acc.Value != "kind" {
		return false
	}

	g, ok := contextGroup(acc.Arg)

	return ok && g == gate.GroupOperation
}

// isImportText reports whether n is the text "import".
func isImportText(n xast.IsNode) bool {
	v, ok := n.(xast.NodeValue)

	return ok && v.Value == types.String(gate.OperationImport)
}

// matchesOnlyImport reports whether pattern matches the kind import and no
// other kind. A pattern that starts with a wildcard, for example "*import",
// also matches state-import, so a gate with it can match. Each other pattern
// that matches import starts with its first letter, and no other kind does.
func matchesOnlyImport(pattern types.Pattern) bool {
	return pattern.Match(types.String(gate.OperationImport)) && !pattern.Match(types.String(gate.OperationStateImport))
}
