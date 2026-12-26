package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// newProfileTree returns an empty open tree.
func newProfileTree() *profileTree {
	return &profileTree{leaves: nil, byKey: map[string]int{}, gone: map[string]mergeLeaf{}}
}

// set stores leaf, replacing the leaf at its key.
func (t *profileTree) set(leaf mergeLeaf) {
	if n, ok := t.byKey[leaf.key]; ok {
		t.leaves[n] = leaf

		return
	}

	t.byKey[leaf.key] = len(t.leaves)
	t.leaves = append(t.leaves, leaf)
}

// remove deletes the leaf at key, if any.
func (t *profileTree) remove(key string) {
	n, ok := t.byKey[key]
	if !ok {
		return
	}

	t.leaves = append(t.leaves[:n], t.leaves[n+1:]...)
	delete(t.byKey, key)

	for i := n; i < len(t.leaves); i++ {
		t.byKey[t.leaves[i].key] = i
	}
}

// merge merges src into t: a later item wins, a map merges key by key, a
// list or a scalar replaces, and a null removes. Replacing or removing a final value of another profile
// fails with ErrFinal, which names the path and both profiles. current names
// the profile that merges, for the error.
func (t *profileTree) merge(src *profileTree, current Profile) error {
	// In order, so that each open gives the same marks.
	for _, key := range slices.Sorted(maps.Keys(src.gone)) {
		t.touch(src.gone[key])
	}

	for _, leaf := range src.leaves {
		if leaf.value == nil {
			if err := t.removeLeaf(leaf, current); err != nil {
				return err
			}

			continue
		}

		if err := t.replaceLeaf(leaf, current); err != nil {
			return err
		}
	}

	// Again, because a leaf of src can hide a record of its own tree.
	for _, leaf := range src.gone {
		t.record(leaf)
	}

	return nil
}

// replaceLeaf sets leaf, invalidating the subtree below it and the scalar or
// list above it. A final value in the way fails.
func (t *profileTree) replaceLeaf(leaf mergeLeaf, current Profile) error {
	hidden := append(t.under(leaf.key), t.above(leaf.key)...)
	if err := t.checkFinal(leaf.key, hidden, current); err != nil {
		return err
	}

	t.forget(leaf)
	t.removeAll(hidden, leaf.key)
	t.set(leaf)

	return nil
}

// removeLeaf removes the subtree at the key of leaf. A final value in the subtree, or
// above it, fails.
func (t *profileTree) removeLeaf(leaf mergeLeaf, current Profile) error {
	under := t.under(leaf.key)
	if err := t.checkFinal(leaf.key, append(t.above(leaf.key), under...), current); err != nil {
		return err
	}

	t.removeAll(under, "")

	// The key goes away, whatever an expression at or under it computed. A value above
	// the key stays, so an expression above it still counts.
	maps.DeleteFunc(t.gone, func(key string, _ mergeLeaf) bool { return atOrUnder(leaf.key, key) })

	return nil
}

// checkFinal fails when one of the leaves at keys is a final value of another profile.
func (t *profileTree) checkFinal(key string, keys []string, current Profile) error {
	for _, k := range keys {
		if old := t.leaves[t.byKey[k]]; old.final && old.from != current.ID {
			return finalError(key, old, current)
		}
	}

	return nil
}

// under returns the keys of the leaves at and under key. No leaf is under another one,
// so a leaf at key is the only one.
func (t *profileTree) under(key string) []string {
	if _, ok := t.byKey[key]; ok {
		return []string{key}
	}

	var out []string

	for i := range t.leaves {
		if atOrUnder(key, t.leaves[i].key) {
			out = append(out, t.leaves[i].key)
		}
	}

	return out
}

// above returns the keys of the leaves above key: a scalar or a list, never a map.
func (t *profileTree) above(key string) []string {
	var out []string

	for parent := range parents(key) {
		if _, ok := t.byKey[parent]; ok {
			out = append(out, parent)
		}
	}

	return out
}

// removeAll removes the leaves at keys, apart from the one at keep.
func (t *profileTree) removeAll(keys []string, keep string) {
	for _, key := range keys {
		if key != keep {
			t.remove(key)
		}
	}
}

// parents returns each key above key. A dot inside a segment has a backslash before it,
// and no key ends in one backslash, so a cut there names no key.
func parents(key string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for i := range len(key) {
			if key[i] == '.' && !yield(key[:i]) {
				return
			}
		}
	}
}

// forget updates the marks of the keys that leaf changes, before leaf goes into t.
//
// A plain leaf is there whatever the secrets are, and it hides each value at and under
// its key. A leaf with marks can be a null for another value of its secret, and then
// other values are there. So it leaves the same record as a null: see keepMarks.
func (t *profileTree) forget(leaf mergeLeaf) {
	if leaf.marks() != (leafMarks{secret: false, never: false, reach: everyJob()}) {
		t.keepMarks(leaf)

		return
	}

	maps.DeleteFunc(t.gone, func(key string, _ mergeLeaf) bool { return atOrUnder(leaf.key, key) })
}

// atOrUnder reports whether key is parent or a key under it.
func atOrUnder(parent, key string) bool {
	return key == parent || len(key) > len(parent) && key[len(parent)] == '.' && strings.HasPrefix(key, parent)
}

// finalError names the refusal of a final value.
func finalError(key string, old mergeLeaf, current Profile) error {
	return fmt.Errorf("%w: path %q is final in profile %q and profile %q replaces it",
		ErrFinal, key, old.fromName, current.Name)
}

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
		leaf.reach = leaf.reach.and(got.reach)

		computed := &profileTree{leaves: []mergeLeaf{leaf}, byKey: map[string]int{leaf.key: 0}, gone: nil}
		if err := merged.merge(computed, p); err != nil {
			return err
		}

		// After the merge, which forgets each earlier null of the key.
		if leaf.value == nil {
			merged.keepMarks(leaf)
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
	values := tree.toMap()

	marks := leafMarks{secret: false, never: false, reach: everyJob()}

	eval := func(inner string) (any, error) {
		reads, err := r.svc.evaluator.Reads(inner)
		if err != nil {
			// The error of the engine may quote the expression, which the
			// open never carries.
			return nil, fmt.Errorf("%w: profile %q has an expression that does not compute",
				ErrReference, p.Name)
		}

		for _, ref := range reads {
			if !pathExists(values, ref) {
				return nil, fmt.Errorf(
					"%w: profile %q reads a path that is not in values: %s",
					ErrReference, p.Name, joinRef(ref),
				)
			}

			marks = marks.and(tree.marksOf(ref))
		}

		// The expression sees only the paths whose marks count above. So a
		// read that Reads does not name finds no value, and no value can lose
		// its mark.
		out, err := r.svc.evaluator.Eval(ctx, inner, valuesAt(values, reads))
		if err != nil {
			return nil, evalError(err, p, tmpl.leaf.key)
		}

		if err := r.spend(out.Value); err != nil {
			return nil, err
		}

		return out.Value, nil
	}

	value, err := renderTemplate(tmpl.source, eval)
	if err != nil {
		return templateResult{}, err
	}

	return templateResult{leafMarks: marks, value: value}, nil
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

// joinRef joins path segments for an error.
func joinRef(ref []string) string {
	if len(ref) == 0 {
		return "values"
	}

	return "values." + strings.Join(ref, ".")
}

// pathExists reports whether ref resolves in values.
func pathExists(values map[string]any, ref []string) bool {
	var current any = values

	for _, seg := range ref {
		next, ok := current.(map[string]any)
		if !ok {
			return false
		}

		current, ok = next[seg]
		if !ok {
			return false
		}
	}

	return true
}

// valuesAt answers a copy of values that holds only the parts at reads. Each
// read exists in values.
func valuesAt(values map[string]any, reads [][]string) map[string]any {
	out := map[string]any{}

	// The shortest read comes first: it holds each longer read under it.
	sorted := slices.SortedStableFunc(slices.Values(reads), func(a, b []string) int { return len(a) - len(b) })

	for n, ref := range sorted {
		if len(ref) == 0 {
			return values
		}

		held := slices.ContainsFunc(sorted[:n], func(up []string) bool { return slices.Equal(up, ref[:len(up)]) })
		if held {
			continue
		}

		var part any = values

		for _, seg := range ref {
			level, ok := part.(map[string]any)
			if !ok {
				break
			}

			part = level[seg]
		}

		setNested(out, ref, part)
	}

	return out
}

// leafMarks are the marks of the leaves under a path.
type leafMarks struct {
	secret bool
	never  bool
	reach  reach
}

// and returns the marks of a value that is made from a value of m and a value of o.
func (m leafMarks) and(o leafMarks) leafMarks {
	return leafMarks{secret: m.secret || o.secret, never: m.never || o.never, reach: m.reach.and(o.reach)}
}

// marksOf answers the marks of the leaves at, under or above ref: an expression that
// reads a secret feeds a secret result. A leaf above ref is a computed map or list
// that ref reads a part of.
func (t *profileTree) marksOf(ref []string) leafMarks {
	marks := leafMarks{secret: false, never: false, reach: everyJob()}

	add := func(leaf mergeLeaf) {
		shared := min(len(ref), len(leaf.segments))
		if slices.Equal(ref[:shared], leaf.segments[:shared]) {
			marks = marks.and(leaf.marks())
		}
	}

	for _, leaf := range t.leaves {
		// This leaf gives the whole value at ref, so the other marks tell nothing.
		if len(leaf.segments) <= len(ref) && slices.Equal(leaf.segments, ref[:len(leaf.segments)]) {
			return leaf.marks()
		}
		add(leaf)
	}

	for _, leaf := range t.gone {
		add(leaf)
	}

	return marks
}

// marks returns the marks of one leaf.
func (l mergeLeaf) marks() leafMarks {
	return leafMarks{secret: l.secret, never: l.never, reach: l.reach}
}

// with returns l with the marks m too.
func (l mergeLeaf) with(m leafMarks) mergeLeaf {
	both := l.marks().and(m)
	l.secret, l.never, l.reach = both.secret, both.never, both.reach

	return l
}

// keepMarks adds the marks of leaf to each key whose value depends on the value of leaf.
// The value can be a null or not, so the marks of a map can say more than the document
// needs, and never less.
func (t *profileTree) keepMarks(leaf mergeLeaf) {
	t.touch(leaf)
	t.record(leaf)
}

// touch adds the marks of leaf to the values at, under and above its key. With a null in
// the place of leaf, they are there, and else leaf replaces them. So their presence tells
// something about leaf.
func (t *profileTree) touch(leaf mergeLeaf) {
	for parent := range parents(leaf.key) {
		if old, ok := t.gone[parent]; ok {
			t.gone[parent] = old.with(leaf.marks())
		}
	}

	for _, key := range t.under(leaf.key) {
		t.leaves[t.byKey[key]] = t.leaves[t.byKey[key]].with(leaf.marks())
	}

	for _, key := range t.above(leaf.key) {
		old := t.leaves[t.byKey[key]].with(leaf.marks())
		t.leaves[t.byKey[key]] = old

		// leaf removes the value above it, so the key of that value needs a record.
		t.record(old)
	}
}

// record keeps the marks of leaf at its key, also when the tree has no value there.
func (t *profileTree) record(leaf mergeLeaf) {
	if old, ok := t.gone[leaf.key]; ok {
		leaf = leaf.with(old.marks())
	}

	t.gone[leaf.key] = leaf
}

// toMap rebuilds the nested values of the tree.
func (t *profileTree) toMap() map[string]any {
	out := map[string]any{}

	for _, leaf := range t.leaves {
		setNested(out, leaf.segments, leaf.value)
	}

	return out
}

// setNested sets segments to value in root, making maps on the way. A
// conflict keeps the last write: the merge already resolved conflicts.
func setNested(root map[string]any, segments []string, value any) {
	current := root

	for _, seg := range segments[:len(segments)-1] {
		next, ok := current[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[seg] = next
		}

		current = next
	}

	current[segments[len(segments)-1]] = value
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

// selectPaths answers the session leaves of tree: the asked paths, or every
// path but the never-store ones. An asked never-store path refuses the open
// with ErrNeverStore, which names the path. A never-store value never reaches
// a session.
func (r *openResolver) selectPaths(tree *profileTree, root Profile) (map[string]sessionLeaf, error) {
	out := map[string]sessionLeaf{}

	if r.asked == nil {
		for _, leaf := range tree.leaves {
			if leaf.never {
				continue
			}

			out[leaf.key] = sessionLeaf{Value: leaf.value, Secret: leaf.secret}
		}

		return out, nil
	}

	for path := range r.asked {
		n, ok := tree.byKey[path]
		if !ok {
			return nil, fmt.Errorf("%w: open of %s asks a path that is not in values: %q",
				ErrInvalid, root.Name, path)
		}

		leaf := tree.leaves[n]
		if leaf.never {
			return nil, fmt.Errorf("%w: open of %s asks the never-store path %q",
				ErrNeverStore, root.Name, path)
		}

		out[path] = sessionLeaf{Value: leaf.value, Secret: leaf.secret}
	}

	return out, nil
}
