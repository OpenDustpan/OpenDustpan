package expr

import (
	"errors"
	"reflect"
	"slices"

	exprlang "github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	exprruntime "github.com/expr-lang/expr/vm/runtime"
)

// The names of the functions that count the work of an operator, of a builtin
// or of a loop. They hold a space, as the names in work.go do.
const (
	inName        = "dustpan in"
	equalName     = "dustpan =="
	lessName      = "dustpan <"
	moreName      = "dustpan >"
	lessEqualName = "dustpan <="
	moreEqualName = "dustpan >="
	textName      = "dustpan text"
	itemsName     = "dustpan items"
	stepName      = "dustpan step"
)

var errArity = errors.New("a counted function got another number of arguments")

// valueFunctions returns the options of the functions that count the items and
// the bytes that an operation reads. Without them, one operation on a large
// list runs to its end after the time limit, and keeps its slot.
func (m *meter) valueFunctions() []exprlang.Option {
	two := func(any, any) bool { return false }
	one := func(any) any { return nil }

	return []exprlang.Option{
		exprlang.Function(inName, binary(m.in), two),
		exprlang.Function(equalName, binary(m.equal), two),
		exprlang.Function(lessName, binary(m.ordered(exprruntime.Less)), two),
		exprlang.Function(moreName, binary(m.ordered(exprruntime.More)), two),
		exprlang.Function(lessEqualName, binary(m.ordered(exprruntime.LessOrEqual)), two),
		exprlang.Function(moreEqualName, binary(m.ordered(exprruntime.MoreOrEqual)), two),
		exprlang.Function(textName, unary(m.text), one),
		exprlang.Function(itemsName, unary(m.items), one),
		exprlang.Function(stepName, unary(m.step), one),
	}
}

// binary adapts f to a function of the library with two arguments.
func binary(f func(a, b any) (bool, error)) func(args ...any) (any, error) {
	return func(args ...any) (any, error) {
		if len(args) != twoArgs {
			return nil, errArity
		}

		return f(args[0], args[1])
	}
}

// unary adapts a count to a function of the library that answers its argument.
func unary(count func(v any) error) func(args ...any) (any, error) {
	return func(args ...any) (any, error) {
		if len(args) != 1 {
			return nil, errArity
		}

		return args[0], count(args[0])
	}
}

// step counts one turn of a loop.
func (m *meter) step(any) error { return m.charge(1, 1) }

// text counts the bytes of v when v is a string: len, int and float read each
// byte of a string, and only the header of a list.
func (m *meter) text(v any) error {
	return m.charge(1+commonLen(v, v), 1)
}

// items counts the items of v, also in the lists that v holds: max, min, mean
// and median read each of them. A list can hold the same list many times, so
// the count can be far above the size of the environment.
func (m *meter) items(v any) error {
	if err := m.charge(1, 1); err != nil {
		return err
	}

	list := reflect.ValueOf(v)
	if !isList(list) {
		return nil
	}

	for i := range list.Len() {
		if err := m.items(list.Index(i).Interface()); err != nil {
			return err
		}
	}

	return nil
}

// in is the operator in.
func (m *meter) in(needle, set any) (bool, error) {
	list := reflect.ValueOf(set)
	if !isList(list) {
		// A lookup of a key reads the key only.
		if err := m.text(needle); err != nil {
			return false, err
		}

		return exprruntime.In(needle, set), nil
	}

	for i := range list.Len() {
		same, err := m.equal(list.Index(i).Interface(), needle)
		if same || err != nil {
			return same, err
		}
	}

	return false, nil
}

// equal is the operator ==. It counts first: the compare of the library cannot
// be stopped.
func (m *meter) equal(a, b any) (bool, error) {
	if _, err := m.countEqual(a, b); err != nil {
		return false, err
	}

	return exprruntime.Equal(a, b), nil
}

// ordered returns the operator compare, which reads both strings up to the
// first difference.
func (m *meter) ordered(compare func(a, b any) bool) func(a, b any) (bool, error) {
	return func(a, b any) (bool, error) {
		if err := m.charge(1+commonLen(a, b), 1); err != nil {
			return false, err
		}

		return compare(a, b), nil
	}
}

// commonLen returns the length of the shorter of two strings, or 0.
func commonLen(a, b any) int {
	x, okx := a.(string)
	y, oky := b.(string)

	if !okx || !oky {
		return 0
	}

	return min(len(x), len(y))
}

// countEqual counts the values that a compare of a and b reads. It never counts
// less than the compare reads. It answers false when the compare is sure to
// stop here, so that a compare that ends at its first item costs one item.
func (m *meter) countEqual(a, b any) (bool, error) {
	if err := m.charge(1+commonLen(a, b), 1); err != nil {
		return false, err
	}

	x, y := reflect.ValueOf(a), reflect.ValueOf(b)

	switch {
	case isList(x) && isList(y):
		return m.countLists(x, y)
	case sameKind(x, y, reflect.Map):
		return m.countMaps(x, y)
	case sameKind(x, y, reflect.Struct):
		return m.countFields(x, y)
	default:
		return exprruntime.Equal(a, b), nil
	}
}

func (m *meter) countLists(x, y reflect.Value) (bool, error) {
	if x.Len() != y.Len() {
		return false, nil
	}

	for i := range x.Len() {
		same, err := m.countEqual(x.Index(i).Interface(), y.Index(i).Interface())
		if !same || err != nil {
			return false, err
		}
	}

	return true, nil
}

// countMaps counts each entry, also after a difference: the compare reads the
// entries in an order that is not known.
func (m *meter) countMaps(x, y reflect.Value) (bool, error) {
	if x.Len() != y.Len() {
		return false, nil
	}

	for entries := x.MapRange(); entries.Next(); {
		if err := m.charge(1+len(entries.Key().String()), 1); err != nil {
			return false, err
		}

		other := y.MapIndex(entries.Key())
		if !other.IsValid() {
			continue
		}

		if _, err := m.countEqual(entries.Value().Interface(), other.Interface()); err != nil {
			return false, err
		}
	}

	return true, nil
}

// countFields counts each field of two structs of selfservice.Env. Each field
// of these types is exported.
func (m *meter) countFields(x, y reflect.Value) (bool, error) {
	for i := range x.NumField() {
		if _, err := m.countEqual(x.Field(i).Interface(), y.Field(i).Interface()); err != nil {
			return false, err
		}
	}

	return true, nil
}

// sameKind reports whether x and y have one type of the kind kind.
func sameKind(x, y reflect.Value, kind reflect.Kind) bool {
	return x.Kind() == kind && y.IsValid() && x.Type() == y.Type()
}

func isList(v reflect.Value) bool {
	return v.Kind() == reflect.Slice || v.Kind() == reflect.Array
}

// valueOperator returns the name of the function that replaces the operator
// op, or false for an operator that reads two numbers or no value.
func valueOperator(op string) (string, bool) {
	name, ok := map[string]string{
		"in": inName, "==": equalName, "!=": equalName,
		"<": lessName, ">": moreName, "<=": lessEqualName, ">=": moreEqualName,
	}[op]

	return name, ok
}

// countOperator replaces the operator of n with the function that counts its
// work. An operator with a literal stays as it is, because it reads at most
// the literal, which the size limit of the source bounds.
func countOperator(node nodeRef, n *ast.BinaryNode) {
	name, ok := valueOperator(n.Operator)
	if !ok || isLiteral(n.Right) || (n.Operator != "in" && isLiteral(n.Left)) {
		return
	}

	call := countCall(name, n.Left, n.Right)
	if n.Operator == "!=" {
		ast.Patch(node, &ast.UnaryNode{Operator: "not", Node: call})

		return
	}

	ast.Patch(node, call)
}

// countArgument counts what the builtin n reads of its first argument.
func countArgument(n *ast.BuiltinNode) {
	if len(n.Arguments) == 0 {
		return
	}

	name := ""

	switch n.Name {
	case "len", "int", "float":
		name = textName
	case "max", "min", "mean", "median":
		for i, arg := range n.Arguments {
			n.Arguments[i] = countCall(itemsName, arg)
		}

		return
	case "count", "sum":
		// With a closure, step counts the loop.
		if len(n.Arguments) == 1 {
			name = itemsName
		}
	default:
	}

	// The compiler joins these with the loop of their argument, which step
	// counts. A call between them would build the list first.
	if name == "" || isLoop(n.Arguments[0]) {
		return
	}

	n.Arguments[0] = countCall(name, n.Arguments[0])
}

func countCall(name string, args ...ast.Node) *ast.CallNode {
	return &ast.CallNode{Callee: &ast.IdentifierNode{Value: name}, Arguments: args}
}

// isLoop reports whether n is a filter or a map.
func isLoop(n ast.Node) bool {
	b, ok := n.(*ast.BuiltinNode)

	return ok && (b.Name == "filter" || b.Name == "map")
}

// isLiteral reports whether n is a literal, or a list of literals.
func isLiteral(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.NilNode, *ast.BoolNode, *ast.IntegerNode, *ast.FloatNode, *ast.StringNode:
		return true
	case *ast.ArrayNode:
		return !slices.ContainsFunc(x.Nodes, func(item ast.Node) bool { return !isLiteral(item) })
	default:
		return false
	}
}
