package profile

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// nullForm is what one document says about the key m or a key under it.
type nullForm struct {
	key      string
	value    any
	computed bool
}

// writeSecret is the value of a form that is a write secret itself.
const writeSecret = "secret"

// nullForms are the forms of one document: nothing, a plain value, a null, and an
// expression that reads the write secret, each at m, at m.x and at m.x.y.
func nullForms() []nullForm {
	return []nullForm{
		{key: "", value: nil, computed: false},
		{key: "m", value: "1", computed: false},
		{key: "m", value: nil, computed: false},
		{key: "m", value: nil, computed: true},
		{key: "m.x", value: "1", computed: false},
		{key: "m.x", value: nil, computed: false},
		{key: "m.x", value: nil, computed: true},
		{key: "m.x.y", value: "1", computed: false},
		{key: "m.x.y", value: nil, computed: false},
		{key: "m.x.y", value: nil, computed: true},
		{key: "m.x.z", value: "3", computed: false},
		{key: "m.x", value: writeSecret, computed: false},
	}
}

// nullTree opens a document of the form f over imports. secret is the value of the
// write secret that an expression reads. It returns nil when the open fails, because a
// null removes a part of a computed map: the failure is the same for each job.
func nullTree(t *testing.T, f nullForm, secret any, imports ...*profileTree) *profileTree {
	t.Helper()

	var (
		p Profile
		s Service
		r openResolver
	)

	s.evaluator = pathEvaluator{}
	r.svc, r.budget = &s, MaxResultBytes

	tree := treeOf(t)

	for _, src := range imports {
		if src == nil {
			return nil
		}

		if err := tree.merge(t.Context(), src, p); err != nil {
			return failedOpen(t, err)
		}
	}

	own := treeOf(t)

	var templates []templateLeaf

	switch leaf := treeLeaf(f.key, "", false, everyJob()); {
	case f.key == "":
	case f.computed:
		templates = append(templates, templateLeaf{leaf: *leaf, source: "${ values.w.s }"})
	default:
		leaf.value = f.value
		if f.value == writeSecret {
			leaf.secret, leaf.reach = true, reachOf(AccessWrite)
		}

		own = treeOf(t, leaf)
	}

	if err := tree.merge(t.Context(), own, p); err != nil {
		return failedOpen(t, err)
	}

	w := treeLeaf("w.s", "", true, reachOf(AccessWrite))
	w.value = secret

	if _, err := tree.set(w); err != nil {
		t.Fatalf("set: %v", err)
	}

	if err := r.computeTemplates(t.Context(), p, tree, templates); err != nil {
		return failedOpen(t, err)
	}

	delete(tree.root.children, "w")

	return tree
}

// failedOpen returns no tree for the one error that an open of these forms can have.
func failedOpen(t *testing.T, err error) *profileTree {
	t.Helper()

	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("open: %v", err)
	}

	return nil
}

// planView is what a plan sees of tree: each value that it can get, and all the values
// together when an expression that reads them can reach a plan. It is nil for no tree.
func planView(tree *profileTree) map[string]any {
	if tree == nil {
		return nil
	}

	out := map[string]any{}

	for _, n := range tree.root.appendLeaves(nil) {
		if n.leaf.value != nil && n.leaf.reach.plan {
			out[n.leaf.key] = n.leaf.value
		}
	}

	marks := noMarks()
	if value, ok := tree.read(nil, &marks); ok && marks.reach.plan {
		out["all the values"] = value
	}

	return out
}

// openBeside opens the last of forms, which imports all the others.
func openBeside(t *testing.T, forms []nullForm, secret any) map[string]any {
	t.Helper()

	last := len(forms) - 1
	trees := make([]*profileTree, 0, last)

	for _, f := range forms[:last] {
		trees = append(trees, nullTree(t, f, secret))
	}

	return planView(nullTree(t, forms[last], secret, trees...))
}

// openChain opens the last of forms. Each one imports the one before it.
func openChain(t *testing.T, forms []nullForm, secret any) map[string]any {
	t.Helper()

	tree := treeOf(t)
	for _, f := range forms {
		tree = nullTree(t, f, secret, tree)
	}

	return planView(tree)
}

// openMixed opens a document that imports the first of forms and a chain of the others.
func openMixed(t *testing.T, forms []nullForm, secret any) map[string]any {
	t.Helper()

	first, chain := nullTree(t, forms[0], secret), treeOf(t)
	for _, f := range forms[1:] {
		chain = nullTree(t, f, secret, chain)
	}

	return planView(nullTree(t, nullForms()[0], secret, first, chain))
}

// TestAPlanSeesNothingOfAWriteSecret opens each combination of four documents three
// times. The write secret gives a null, a text and a map. A plan must see the same
// values each time.
func TestAPlanSeesNothingOfAWriteSecret(t *testing.T) {
	t.Parallel()

	const documents = 4

	all := nullForms()

	total := 1
	for range documents {
		total *= len(all)
	}

	for n := range total {
		forms := make([]nullForm, 0, documents)

		for range documents {
			forms = append(forms, all[n%len(all)])
			n /= len(all)
		}

		for name, open := range map[string]func(*testing.T, []nullForm, any) map[string]any{
			"imports": openBeside, "chain": openChain, "import and chain": openMixed,
		} {
			null := open(t, forms, noValue)

			for _, secret := range []any{"2", map[string]any{"y": "2"}} {
				value := open(t, forms, secret)
				if null != nil && value != nil && !reflect.DeepEqual(null, value) {
					t.Errorf("%s %s: a plan sees %v and %v", name, fmt.Sprint(forms), null, value)
				}
			}
		}
	}
}

// TestAPlainValueForgetsANull replaces a key whose expression gave a null. The value
// tells nothing about the expression, so it has no mark.
func TestAPlainValueForgetsANull(t *testing.T) {
	t.Parallel()

	null := nullTree(t, nullForm{key: "m.x", value: nil, computed: true}, noValue)

	for f, ref := range map[nullForm][]string{
		{key: "m.x", value: "1", computed: false}:   {"m"},
		{key: "m.x", value: nil, computed: false}:   {"m"},
		{key: "m.x.y", value: "1", computed: false}: {"m", "x", "y"},
	} {
		tree := nullTree(t, f, noValue, null)
		if tree == nil {
			t.Errorf("%v: the open fails", f)

			continue
		}

		if m := marksAt(tree, ref...); m.secret || m.reach != everyJob() {
			t.Errorf("%v: %v has the marks of a value that the profile replaced", f, ref)
		}
	}
}

// TestAReplacedNullJoinsTheMarks puts a write secret under a key whose expression read a
// read secret and gave a null. The key without the write secret has the marks of both.
func TestAReplacedNullJoinsTheMarks(t *testing.T) {
	t.Parallel()

	null := treeLeaf("m.x", "", true, reachOf(AccessRead))
	null.value = nil

	gone := treeLeaf("m.x.y", "", false, everyJob())
	gone.value = nil

	tree := treeOf(t)

	for _, leaf := range []*mergeLeaf{null, treeLeaf("m.x.y", "1", true, reachOf(AccessWrite)), gone} {
		var p Profile
		if err := tree.mergeLeaf(leaf, p); err != nil {
			t.Fatalf("mergeLeaf: %v", err)
		}
	}

	if m := marksAt(tree, "m"); m.reach.access(m.secret) != AccessNone {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessNone)
	}
}

// mergeInOrder merges leaves into an empty tree.
func mergeInOrder(t *testing.T, leaves ...*mergeLeaf) *profileTree {
	t.Helper()

	tree := treeOf(t)

	for _, leaf := range leaves {
		var p Profile
		if err := tree.mergeLeaf(leaf, p); err != nil {
			t.Fatalf("mergeLeaf: %v", err)
		}
	}

	return tree
}

// TestAMarkedValueKeepsTheRecordsUnderIt replaces a map that depends on a read secret by
// a write secret. A read of the map above has the marks of both.
func TestAMarkedValueKeepsTheRecordsUnderIt(t *testing.T) {
	t.Parallel()

	tree := mergeInOrder(t, treeLeaf("m.x.y", "1", true, reachOf(AccessRead)),
		treeLeaf("m.x", "2", true, reachOf(AccessWrite)))

	if m := marksAt(tree, "m"); m.reach.access(m.secret) != AccessNone {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessNone)
	}

	if tree.leafAt([]string{"m", "x", "y"}) != nil {
		t.Error("the value under the new one is still there")
	}
}

// TestARecordAboveJoinsTheMarks puts a write secret at a path under a value that a read
// secret replaced. A read of the path between them has the marks of both.
func TestARecordAboveJoinsTheMarks(t *testing.T) {
	t.Parallel()

	null := treeLeaf("m.x", "", true, reachOf(AccessRead))
	null.value = nil

	// The plain value removes the null, so that m.x has a record and no leaf.
	tree := mergeInOrder(t, null, treeLeaf("m.x.v", "3", false, everyJob()),
		treeLeaf("m.x.y.z", "1", true, reachOf(AccessWrite)))

	if m := marksAt(tree, "m", "x", "y"); m.reach.access(m.secret) != AccessNone {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessNone)
	}

	for _, rec := range tree.root.appendRecords(nil, nil) {
		if len(rec.segments) == 2 && rec.marks.reach.access(rec.marks.secret) != AccessNone {
			t.Errorf("record of m.x: access %q, want %q", rec.marks.reach.access(rec.marks.secret), AccessNone)
		}
	}
}

// TestAReadCountsALeafWithNoRecord reads a map in a tree whose secret has no record.
func TestAReadCountsALeafWithNoRecord(t *testing.T) {
	t.Parallel()

	tree := treeOf(t, treeLeaf("m.k", "1", true, reachOf(AccessWrite)))
	if m := marksAt(tree, "m"); !m.secret || m.reach.plan {
		t.Errorf("marks %+v, want a write secret", m)
	}
}

// TestAMergeLeavesItsSourceAsItIs merges one import into a tree and marks its value
// there. The import, which another profile can use too, keeps its plain value.
func TestAMergeLeavesItsSourceAsItIs(t *testing.T) {
	t.Parallel()

	src, tree := treeOf(t, treeLeaf("m.x.y", "1", false, everyJob())), treeOf(t)

	var p Profile
	if err := tree.merge(t.Context(), src, p); err != nil {
		t.Fatalf("merge: %v", err)
	}

	tree.touch([]string{"m", "x"}, leafMarks{secret: true, never: false, reach: reachOf(AccessWrite)})

	if m := marksAt(tree, "m", "x", "y"); !m.secret {
		t.Error("the value in the tree has no mark")
	}

	if m := marksAt(src, "m", "x", "y"); m != noMarks() {
		t.Errorf("the value in the import has the marks %+v", m)
	}
}

// TestRecordsKeepTheirPaths reads the records of paths that share their start.
func TestRecordsKeepTheirPaths(t *testing.T) {
	t.Parallel()

	keys := []string{"a.b.c.d.e", "a.b.c.d.f", "a.b.c.g", "a.b.h.i", "a.b.h.j"}
	tree := treeOf(t)

	for _, key := range keys {
		if err := tree.record(strings.Split(key, "."), noMarks()); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	got := make([]string, 0, len(keys))
	for _, rec := range tree.root.appendRecords(nil, nil) {
		got = append(got, strings.Join(rec.segments, "."))
	}

	slices.Sort(got)

	if !slices.Equal(got, keys) {
		t.Errorf("records %q, want %q", got, keys)
	}
}

// TestAMergeOfRecordsStopsWhenTheContextEnds ends the context during each of the two
// walks over the records of an import.
func TestAMergeOfRecordsStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	const records = 10

	src := treeOf(t)
	for n := range records {
		if err := src.record([]string{"m", strconv.Itoa(n)}, noMarks()); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	for _, checks := range []int{1, records + 1} {
		var p Profile
		if err := treeOf(t).merge(&endingContext{checks: checks}, src, p); !errors.Is(err, context.Canceled) {
			t.Errorf("%d checks: merge error = %v, want context.Canceled", checks, err)
		}
	}

	ctx := &endingContext{checks: 3 * records}

	var p Profile
	if err := treeOf(t).merge(ctx, src, p); err != nil || ctx.checks != records {
		t.Errorf("merge error = %v with %d checks left, want one check for each record and walk", err, ctx.checks)
	}
}
