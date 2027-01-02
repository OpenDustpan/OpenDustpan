package expr

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	exprlang "github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
	"github.com/expr-lang/expr/vm"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/profile"
)

var _ profile.Evaluator = (*Evaluator)(nil)

// valueEnvKey is the only name of the environment of a profile expression.
const valueEnvKey = "values"

// forbiddenValueNames are the expression roots that read outside values.
// values.<name> still reads a values key called that: the check skips a name
// after a dot or a quoted index.
var forbiddenValueNames = regexp.MustCompile(`(^|[^.\w'"])` + `(providers|imports|profiles|context)` + `\b`)

// valueEnvRx finds the name of the whole environment.
var valueEnvRx = regexp.MustCompile(`\$env\b`)

// Eval implements profile.Evaluator: it computes source against the merged
// plain values. The environment holds values only.
func (e *Evaluator) Eval(ctx context.Context, source string, values map[string]any) (profile.Evaluation, error) {
	if err := checkValueSource(source); err != nil {
		return profile.Evaluation{}, err
	}

	if err := ctx.Err(); err != nil {
		return profile.Evaluation{}, fmt.Errorf("%w: %w", profile.ErrUnfinished, err)
	}

	env := map[string]any{valueEnvKey: values}

	// The time limit starts before the compile, and the meter of the compile
	// reads the same context, as run does in expr.go.
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	prog, err := compileValues(source, env, newMeter(ctx.Err))
	if err != nil {
		return profile.Evaluation{}, err
	}

	select {
	case e.limiter.slots <- struct{}{}:
	default:
		return profile.Evaluation{}, fmt.Errorf("%w: %w", profile.ErrUnfinished, profile.ErrEvaluatorBusy)
	}

	// The virtual machine of Expr has no way to stop a run from outside. The
	// channel has room for the result, so the goroutine always ends: at the
	// end of the program, or at its next counted call after the time limit
	// (see the package comment). It gives its slot back before it sends the
	// result, so a caller that has the result also has a free slot.
	done := make(chan runResult, 1)

	go func() {
		out, runErr := runValues(prog, env)

		<-e.limiter.slots

		done <- runResult{out: out, err: runErr}
	}()

	select {
	case r := <-done:
		if err := ctx.Err(); err != nil {
			return profile.Evaluation{}, fmt.Errorf("%w: %w", profile.ErrUnfinished, err)
		}

		if r.err != nil {
			return profile.Evaluation{}, r.err
		}

		return profile.Evaluation{Value: r.out, Kind: profile.EvalKindOf(r.out)}, nil
	case <-ctx.Done():
		return profile.Evaluation{}, fmt.Errorf("%w: %w", profile.ErrUnfinished, ctx.Err())
	}
}

// errValueRun is the text of a run that fails or panics. It never holds the
// text of the engine: the text of a failed run can quote a value of the
// merged profile, for example the secret that int(values.password) names.
const errValueRun = "the expression failed when it ran"

// runValues runs prog on env. A failure or a panic answers profile.ErrReference
// with the fixed text errValueRun, never the text of the engine or the panic.
func runValues(prog *vm.Program, env map[string]any) (any, error) {
	var (
		out any
		err error
	)

	func() {
		defer func() {
			if r := recover(); r != nil {
				out, err = nil, fmt.Errorf("%w: %s", profile.ErrReference, errValueRun)
			}
		}()

		out, err = runMachine(prog, env)
	}()

	return out, err
}

// errValueWork is the text of a run above the work budget.
const errValueWork = "the expression needs more work than one run allows"

// runMachine runs prog on env. A failed run answers profile.ErrReference with
// the fixed text errValueRun, and a run above the work budget answers
// profile.ErrLimit with the fixed text errValueWork.
func runMachine(prog *vm.Program, env map[string]any) (any, error) {
	machine := vm.VM{
		Stack:        nil,
		Scopes:       nil,
		Variables:    nil,
		MemoryBudget: selfservice.ExprMemoryBudget,
	}

	out, runErr := machine.Run(prog, env)
	if errors.Is(runErr, errWork) {
		return nil, fmt.Errorf("%w: %s", profile.ErrLimit, errValueWork)
	}

	if runErr != nil {
		return nil, fmt.Errorf("%w: %s", profile.ErrReference, errValueRun)
	}

	return out, nil
}

// Check implements profile.Evaluator. It compiles source and does not run it. The
// compiler of the library cannot stop, so a source with a costly pattern can take
// longer than the time limit. The error then stops the caller before the next one.
func (e *Evaluator) Check(ctx context.Context, source string) error {
	if err := checkValueSource(source); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	var none map[string]any

	_, err := compileValues(source, map[string]any{valueEnvKey: none}, newMeter(ctx.Err))

	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%w: %w", profile.ErrUnfinished, ctxErr)
	}

	return err
}

// checkValueSource refuses an empty or oversize source and the names that
// read outside values. A name after a dot or a quoted index still reads a
// values key: values.providers is a key called providers. The check reads the
// source with its quoted strings blanked: text in quotes names no name.
func checkValueSource(source string) error {
	if err := checkValueSize(source); err != nil {
		return err
	}

	bare := blankQuoted(source)

	if valueEnvRx.MatchString(bare) {
		return fmt.Errorf("%w: $env is not a name of an open: the environment holds values only",
			profile.ErrReference)
	}

	if m := forbiddenValueNames.FindStringSubmatch(bare); m != nil {
		return fmt.Errorf("%w: %s is not a name of an open: the environment holds values only",
			profile.ErrReference, m[2])
	}

	return nil
}

// checkValueSize refuses an empty or oversize source.
func checkValueSize(source string) error {
	if source == "" || len(source) > selfservice.MaxExprBytes {
		return fmt.Errorf("%w: an expression has 1 to %d bytes, this one has %d",
			profile.ErrLimit, selfservice.MaxExprBytes, len(source))
	}

	return nil
}

// blankQuoted blanks the quoted strings of an expression with spaces. A
// quoted span that is an index key (after "["), such as values["db-host"],
// stays: it names the key that the expression reads.
func blankQuoted(source string) string {
	var sb strings.Builder

	sb.Grow(len(source))

	scan := quoteScan{quote: 0, escaped: false, index: false}

	for i := range len(source) {
		scan.step(source[i], &sb)
	}

	return sb.String()
}

// quoteScan holds the quoted-string state of blankQuoted.
type quoteScan struct {
	quote   byte
	escaped bool
	// index reports a "[" as the last byte outside a string: the next quoted
	// span is an index key.
	index bool
}

// step writes one byte of source to sb, blanking quoted text that is not an
// index key.
func (q *quoteScan) step(c byte, sb *strings.Builder) {
	if q.quote != 0 {
		q.stepInside(c, sb)

		return
	}

	q.stepOutside(c, sb)
}

// stepInside writes one byte inside a quoted span.
func (q *quoteScan) stepInside(c byte, sb *strings.Builder) {
	if q.index {
		sb.WriteByte(c)
	} else {
		sb.WriteByte(' ')
	}

	q.quote, q.escaped = advanceQuote(q.quote, q.escaped, c)
}

// stepOutside writes one byte outside a quoted span.
func (q *quoteScan) stepOutside(c byte, sb *strings.Builder) {
	switch c {
	case '"', '\'', '`':
		q.quote, q.escaped = c, false

		if q.index {
			sb.WriteByte(c)
		} else {
			sb.WriteByte(' ')
		}
	default:
		sb.WriteByte(c)

		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			q.index = c == '['
		}
	}
}

// advanceQuote moves the quoted-string state past c: it answers the quote
// and escaped values after c.
func advanceQuote(quote byte, escaped bool, c byte) (byte, bool) {
	switch {
	case escaped:
		return quote, false
	case c == '\\':
		return quote, true
	case c == quote:
		return 0, false
	default:
		return quote, false
	}
}

// compileValues compiles source with the environment env. It checks the
// limits and the syntax, as compile does. An unknown name fails with
// profile.ErrReference, because the environment holds values only. Any other
// failure fails with profile.ErrReference too: an expression that does not
// compute never opens. A tree above the node limit fails with
// profile.ErrLimit.
func compileValues(source string, env map[string]any, m *meter) (*vm.Program, error) {
	options := []exprlang.Option{
		exprlang.Env(env),
		exprlang.MaxNodes(selfservice.MaxExprNodes),
		exprlang.AsAny(),
		exprlang.DisableAllBuiltins(),
		exprlang.Function(concatName, concat, concatTypes()...),
		exprlang.Operator("+", concatName),
	}

	options = append(options, m.stringFunctions()...)
	options = append(options, m.valueFunctions()...)

	for _, name := range selfservice.ExprBuiltins() {
		// The meter gives these as functions that count their work.
		if !isMetered(name) {
			options = append(options, exprlang.EnableBuiltin(name))
		}
	}

	refused := &refusals{found: nil}
	names := &unknownNames{found: map[ast.Node]bool{}}
	rewrite := &rewriter{regexps: m.regexps, failed: nil}
	options = append(options, exprlang.Patch(refused), exprlang.Patch(names), exprlang.Patch(rewrite))

	prog, err := safeCompile(source, options)

	if found := append(append([]string(nil), refused.found...), rewrite.failed...); len(found) > 0 {
		return nil, fmt.Errorf("%w: %s", profile.ErrReference, found[0])
	}

	if err != nil {
		return nil, classifyValueErr(err)
	}

	if len(names.found) > 0 {
		return nil, fmt.Errorf("%w: the environment holds %s only", profile.ErrReference, valueEnvKey)
	}

	return prog, nil
}

// unknownNames collects each name that is not values and not a function that the
// source may call, and each call of a member of a value. The compiler of the library
// reports them, but not inside an argument of a function with more than one type, and
// + is one. It changes no node.
type unknownNames struct {
	found map[ast.Node]bool
}

// callable reports whether a call can name this function. The names with a space are
// of the engine: no source can write them.
func callable(name string) bool {
	switch name {
	case concatName, matchesName, containsName, startsWithName, endsWithName:
		return true
	default:
		return slices.Contains(selfservice.ExprBuiltins(), name)
	}
}

// Visit implements ast.Visitor. The walk visits a function name before its call.
func (u *unknownNames) Visit(node nodeRef) {
	switch n := (*node).(type) {
	case *ast.IdentifierNode:
		if n.Value != valueEnvKey {
			u.found[n] = true
		}
	case *ast.CallNode:
		if name, ok := n.Callee.(*ast.IdentifierNode); ok && callable(name.Value) {
			delete(u.found, name)
		} else {
			u.found[n] = true
		}
	default:
	}
}

// classifyValueErr turns a compile error into ErrLimit for the node limit
// and ErrReference for the rest: a name the environment does not hold, and
// any other failure, never opens.
func classifyValueErr(err error) error {
	if isNodeLimit(err.Error()) {
		return fmt.Errorf("%w: an expression has at most %d nodes", profile.ErrLimit, selfservice.MaxExprNodes)
	}

	return fmt.Errorf("%w: %s", profile.ErrReference, firstLine(err.Error()))
}

// Reads implements profile.Evaluator: it finds the reads of source in its
// syntax tree. A scan of the text cannot do this: a comment, a raw string or
// white space can hide a read from a scan that the engine still runs.
func (*Evaluator) Reads(source string) ([][]string, error) {
	if err := checkValueSize(source); err != nil {
		return nil, err
	}

	tree, err := safeParse(source)
	if err != nil {
		return nil, err
	}

	c := &readCollector{paths: map[ast.Node][]string{}, order: nil, env: false, deep: false}
	ast.Walk(&tree.Node, c)

	if c.deep {
		return nil, fmt.Errorf("%w: an expression reads at most %d levels", profile.ErrLimit, profile.MaxDepth)
	}

	if c.env {
		return nil, fmt.Errorf("%w: $env is not a name of an open: the environment holds values only",
			profile.ErrReference)
	}

	out := make([][]string, 0, len(c.paths))

	for _, n := range c.order {
		if path, ok := c.paths[n]; ok {
			out = append(out, path)
		}
	}

	return out, nil
}

// safeParse parses source. A failure or a panic of the parser answers
// profile.ErrReference.
func safeParse(source string) (*parser.Tree, error) {
	var (
		tree *parser.Tree
		err  error
	)

	func() {
		defer func() {
			if r := recover(); r != nil {
				tree, err = nil, errValueParse
			}
		}()

		tree, err = parser.Parse(source)
	}()

	if err != nil || tree == nil {
		return nil, fmt.Errorf("%w: the expression does not parse", profile.ErrReference)
	}

	return tree, nil
}

// errValueParse reports a panic of the parser.
var errValueParse = errors.New("the parser failed")

// readCollector finds the reads of values. The walk visits a node after its
// children, so the path of values.a.b grows from the name values: each member
// with a literal name takes the path of the node below it. A node that is no
// such member leaves the path below it as it is, so the path then names the
// whole subtree.
type readCollector struct {
	// paths holds the longest path so far of each read, by its top node.
	paths map[ast.Node][]string
	// order holds the nodes of paths in the order of the walk.
	order []ast.Node
	// env reports a read of $env, which names the whole environment.
	env bool
	// deep reports a path that is deeper than values can be. Each step copies the
	// path, so a path with no limit costs its square.
	deep bool
}

// Visit implements ast.Visitor.
func (c *readCollector) Visit(node nodeRef) {
	switch n := (*node).(type) {
	case *ast.IdentifierNode:
		c.env = c.env || n.Value == "$env"

		if n.Value == valueEnvKey {
			c.set(n, []string{})
		}
	case *ast.MemberNode:
		base, isRead := c.paths[n.Node]
		name, isLiteral := n.Property.(*ast.StringNode)

		if isRead && len(base) >= profile.MaxDepth {
			c.deep = true

			return
		}

		if isRead && isLiteral && !n.Optional {
			delete(c.paths, n.Node)
			c.set(n, append(slices.Clone(base), name.Value))
		}
	default:
		// Another node leaves the path below it: it can read all of it.
	}
}

// set records path as the read whose top node is n.
func (c *readCollector) set(n ast.Node, path []string) {
	c.paths[n] = path
	c.order = append(c.order, n)
}
