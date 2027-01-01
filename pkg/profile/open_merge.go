package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// computeTemplates computes each template leaf of p against merged, in
// document order, and merges each result. merged holds the imports of p and
// its own literal values: the own tree that the expressions read.
func (r *openResolver) computeTemplates(
	ctx context.Context, p Profile, merged *profileTree, templates []templateLeaf,
) error {
	for _, tmpl := range templates {
		got, err := r.computeTemplate(ctx, p, merged, tmpl)
		if err != nil {
			return err
		}

		// Defense in depth: a save refuses $neverStore without $secret, so each
		// never-store value is a secret already. The never mark still counts as a
		// secret here, so that a stored document of another source cannot lose the
		// mark; it does not rely on the check of the save.
		leaf := tmpl.leaf
		leaf.value, leaf.secret, leaf.never = got.value, leaf.secret || got.secret || got.never,
			leaf.never || got.never
		leaf.reach, leaf.computed = leaf.reach.and(got.reach), true

		if err := merged.mergeLeaf(&leaf, p); err != nil {
			return err
		}
	}

	return nil
}

// templateResult is the computed value of one template with the marks of the paths
// that it read.
type templateResult struct {
	leafMarks

	value any
}

// computeTemplate computes one template against tree and answers the value
// with the marks of the paths that it reads.
func (r *openResolver) computeTemplate(
	ctx context.Context, p Profile, tree *profileTree, tmpl templateLeaf,
) (templateResult, error) {
	marks := noMarks()

	eval := func(inner string) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("compute the values of profile %q: %w", p.Name, err)
		}

		reads, err := r.svc.evaluator.Reads(inner)
		if err != nil {
			// The error of the engine may quote the expression, which the
			// open never carries.
			return nil, fmt.Errorf("%w: profile %q has an expression that does not compute",
				ErrReference, p.Name)
		}

		// The expression sees only the paths whose marks count below. So a
		// read that Reads does not name finds no value, and no value can lose
		// its mark.
		got, missing := tree.at(reads)
		if missing != nil {
			return nil, fmt.Errorf("%w: profile %q reads a path that is not in values: %s",
				ErrReference, p.Name, joinRef(missing))
		}

		marks = marks.and(got.marks)

		return r.evaluate(ctx, p, tmpl.leaf.key, inner, got.values)
	}

	value, err := renderTemplate(tmpl.source, eval)
	if err != nil {
		return templateResult{}, err
	}

	return templateResult{leafMarks: marks, value: value}, nil
}

// evaluate runs one expression of p at the path key over env, and takes the
// size of its value from the budget of the open.
func (r *openResolver) evaluate(
	ctx context.Context, p Profile, key, source string, env map[string]any,
) (any, error) {
	out, err := r.svc.evaluator.Eval(ctx, source, env)
	if ctxErr := ctx.Err(); err != nil && ctxErr != nil {
		return nil, fmt.Errorf("compute the values of profile %q: %w", p.Name, ctxErr)
	}

	if err != nil {
		return nil, evalError(err, p, key)
	}

	if err := r.spend(out.Value); err != nil {
		return nil, err
	}

	return out.Value, nil
}

// evalError is the error of the open for the error err of an expression at the
// path key of p. The error of the engine may quote a value of the environment,
// so the open never carries it.
func evalError(err error, p Profile, key string) error {
	if errors.Is(err, ErrUnfinished) {
		// The run gives no way to tell a slow server from an expression that
		// needs too much work, so the text names both.
		return fmt.Errorf(
			"%w: the expression at path %q of profile %q reached the time limit, or the server had no free run. "+
				"The server can be slow, or the expression can need too much work. "+
				"Open the profile again. If the error stays, make the expression simpler",
			ErrUnfinished,
			key,
			p.Name,
		)
	}

	if errors.Is(err, ErrLimit) {
		return fmt.Errorf(
			"%w: the expression at path %q of profile %q is too large, or it needs more work than one run allows. "+
				"Make the expression simpler, or make the values that it reads smaller",
			ErrLimit, key, p.Name,
		)
	}

	return fmt.Errorf("%w: profile %q has an expression that does not compute", ErrReference, p.Name)
}

// spend takes the size of value from the budget of the open for computed
// values, and returns ErrLimit when the budget ends. An expression can copy a
// value many times, so a small document could else make a value of any size.
// The walk stops when the budget ends, so its work has the same limit.
//
// Defense in depth: Open checks the size of the whole answer too. This check
// stays because the memory is in use before that check.
func (r *openResolver) spend(value any) error {
	r.budget = spendValue(value, r.budget)
	if r.budget < 0 {
		return fmt.Errorf("%w: the computed values of an open have at most %d bytes", ErrLimit, MaxResultBytes)
	}

	return nil
}

// valueCost is the budget that each value takes besides its text. A number
// has at most 24 bytes in JSON, and an interface value takes 16 bytes of memory.
const valueCost = 24

// spendValue returns budget less the size of value: the bytes of each string
// and key, and valueCost for each value. It stops below zero.
func spendValue(value any, budget int) int {
	budget -= valueCost

	if text, ok := value.(string); ok {
		return budget - len(text)
	}

	// A function of the engine can give a typed list, for example a list of
	// strings, so the kind counts and not the type.
	v := reflect.ValueOf(value)
	if kind := v.Kind(); kind == reflect.Slice || kind == reflect.Array {
		for i := 0; i < v.Len() && budget >= 0; i++ {
			budget = spendValue(v.Index(i).Interface(), budget)
		}
	}

	if v.Kind() == reflect.Map {
		for it := v.MapRange(); budget >= 0 && it.Next(); {
			budget = spendValue(it.Value().Interface(), budget-len(it.Key().String()))
		}
	}

	return budget
}

// renderTemplate computes the template source. A string that is exactly one
// placeholder answers the value of the expression, of any type. A
// placeholder inside a longer string answers the string form of the value.
// "$${" writes a literal "${". eval computes one inner expression.
func renderTemplate(source string, eval func(inner string) (any, error)) (any, error) {
	spans, err := splitTemplate(source)
	if err != nil {
		return nil, err
	}

	if len(spans) == 1 && spans[0].expr && spans[0].whole {
		return eval(spans[0].text)
	}

	var sb strings.Builder

	for _, span := range spans {
		if !span.expr {
			sb.WriteString(span.text)

			continue
		}

		value, err := eval(span.text)
		if err != nil {
			return nil, err
		}

		text, err := stringForm(value)
		if err != nil {
			return nil, err
		}

		sb.WriteString(text)
	}

	return sb.String(), nil
}

// stringForm answers the string form of a computed value inside a longer
// string: a string as itself, any other JSON value as its encoding.
func stringForm(value any) (string, error) {
	if s, ok := value.(string); ok {
		return s, nil
	}

	text, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("%w: an expression gave a value that is not JSON", ErrReference)
	}

	return string(text), nil
}

// templateSpan is one span of a template: literal text or one expression.
type templateSpan struct {
	// text is the literal text or the inner expression.
	text string
	// expr reports an expression span.
	expr bool
	// whole reports the only span of a source that is exactly one
	// placeholder.
	whole bool
}

// splitTemplate splits source into literal and expression spans. "$${"
// writes a literal "${".
func splitTemplate(source string) ([]templateSpan, error) {
	var spans []templateSpan

	var literal strings.Builder

	flush := func() {
		if literal.Len() > 0 {
			spans = append(spans, templateSpan{text: literal.String(), expr: false, whole: false})
			literal.Reset()
		}
	}

	i := 0

	for i < len(source) {
		switch {
		case strings.HasPrefix(source[i:], "$${"):
			literal.WriteString("${")
			i += len("$${")
		case strings.HasPrefix(source[i:], "${"):
			inner, next, err := splitPlaceholder(source, i+len("${"))
			if err != nil {
				return nil, err
			}

			flush()
			spans = append(spans, templateSpan{text: inner, expr: true, whole: false})
			i = next
		default:
			literal.WriteByte(source[i])
			i++
		}
	}

	flush()

	for n := range spans {
		spans[n].whole = len(spans) == 1 && spans[n].expr
	}

	if len(spans) == 0 {
		spans = append(spans, templateSpan{text: "", expr: false, whole: false})
	}

	return spans, nil
}

// splitPlaceholder reads the inner expression after "${" at next, balancing
// braces and skipping quoted strings. It answers the inner text and the
// index after the closing "}".
func splitPlaceholder(source string, next int) (string, int, error) {
	depth := 1

	var (
		inner strings.Builder
		quote byte
	)

	for i := next; i < len(source); i++ {
		c := source[i]

		switch {
		case quote != 0:
			inner.WriteByte(c)

			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'' || c == '`':
			quote = c
			inner.WriteByte(c)
		case c == '{':
			depth++
			inner.WriteByte(c)
		case c == '}':
			depth--

			if depth == 0 {
				return inner.String(), i + 1, nil
			}

			inner.WriteByte(c)
		default:
			inner.WriteByte(c)
		}
	}

	return "", 0, fmt.Errorf("%w: an expression never ends: %q", ErrReference, source)
}

// maxNeverStoreNames is the largest number of paths in the error of an open that
// asks never-store values.
const maxNeverStoreNames = 20

// selectPaths answers the values of the asked paths. An empty asked map means each
// path. An asked never-store path refuses the open with ErrNeverStore, also when
// the open asks each path: a value that is missing with no word would look like a
// value that the profile does not have. A never-store value never reaches a session.
//
// A path counts as never-store too when a never-store value decides if it has a value:
// success would else show something about that value.
//
// The error names paths only. The caller has profile:open on each profile that the
// open read, because the open checks it before it reads each revision.
func (r *openResolver) selectPaths(tree *profileTree, root Profile) (map[string]sessionLeaf, error) {
	if r.asked == nil {
		return everyPath(tree, root)
	}

	out := map[string]sessionLeaf{}

	var never []string

	for path, segments := range r.asked {
		if tree.neverStoreAt(segments) {
			never = append(never, path)

			continue
		}

		leaf := tree.leafAt(segments)
		if leaf == nil || leaf.value == nil {
			return nil, fmt.Errorf("%w: open of %s asks a path that is not in values: %q",
				ErrInvalid, root.Name, path)
		}

		out[path] = sessionLeaf{Value: leaf.value, Secret: leaf.secret}
	}

	if len(never) > 0 {
		return nil, neverStoreError(root.Name, never)
	}

	return out, nil
}

// everyPath answers the value of each path of tree, as selectPaths does.
func everyPath(tree *profileTree, root Profile) (map[string]sessionLeaf, error) {
	out := map[string]sessionLeaf{}

	var never []string

	for _, n := range tree.root.appendLeaves(nil) {
		// A computed null of a never-store value counts too: the caller must not learn
		// from its absence that the result is null.
		if n.leaf.never {
			never = append(never, n.leaf.key)
		}

		if n.leaf.value != nil {
			out[n.leaf.key] = sessionLeaf{Value: n.leaf.value, Secret: n.leaf.secret}
		}
	}

	for _, rec := range tree.root.appendRecords(nil, nil) {
		if rec.marks.never {
			never = append(never, joinPaths(rec.segments))
		}
	}

	if len(never) > 0 {
		return nil, neverStoreError(root.Name, never)
	}

	return out, nil
}

// neverStoreError names the never-store paths that an open asked, in order, and
// what the caller can do.
func neverStoreError(name Name, paths []string) error {
	slices.Sort(paths)
	paths = slices.Compact(paths)

	more := ""
	if n := len(paths) - maxNeverStoreNames; n > 0 {
		paths, more = paths[:maxNeverStoreNames], fmt.Sprintf(" and %d more", n)
	}

	return fmt.Errorf("%w: open of %s asks the never-store paths %q%s: "+
		"list the paths that you want in paths, without these",
		ErrNeverStore, name, paths, more)
}
