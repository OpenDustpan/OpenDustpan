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

// The values of a computed form that reads a read secret in place of the write secret.
const (
	readsNull  = "reads null"
	readsValue = "reads a value"
)

// twoSecretForms are the nullForms, and expressions that read a read secret. The read
// secret has the same value in each open, and a plan can see it.
func twoSecretForms() []nullForm {
	forms := nullForms()

	for _, key := range []string{"m", "m.x", "m.x.y"} {
		for _, value := range []string{readsNull, readsValue} {
			forms = append(forms, nullForm{key: key, value: value, computed: true})
		}
	}

	return forms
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

		// The trees of one open share a budget.
		tree.paths.left -= MaxOpenPaths - src.paths.left

		if err := tree.merge(t.Context(), src, p); err != nil {
			return failedOpen(t, err)
		}
	}

	own := treeOf(t)

	var templates []templateLeaf

	switch leaf := treeLeaf(f.key, "", false, everyJob()); {
	case f.key == "":
	case f.computed:
		source := map[any]string{
			nil: "${ values.w.s }", readsNull: "${ values.w.null }", readsValue: "${ values.w.value }",
		}[f.value]
		templates = append(templates, templateLeaf{leaf: *leaf, source: source})
	default:
		leaf.value = f.value
		if f.value == writeSecret {
			leaf.secret, leaf.never, leaf.reach = true, true, reachOf(AccessWrite)
		}

		own = treeOf(t, leaf)
		tree.paths.left -= MaxOpenPaths - own.paths.left
	}

	if err := tree.merge(t.Context(), own, p); err != nil {
		return failedOpen(t, err)
	}

	w := treeLeaf("w.s", "", true, reachOf(AccessWrite))
	w.value, w.never = secret, true

	null := treeLeaf("w.null", "", true, reachOf(AccessRead))
	null.value = noValue

	for _, leaf := range []*mergeLeaf{w, null, treeLeaf("w.value", "9", true, reachOf(AccessRead))} {
		if _, err := tree.set(leaf); err != nil {
			t.Fatalf("set: %v", err)
		}
	}

	if err := r.computeTemplates(t.Context(), p, tree, templates); err != nil {
		return failedOpen(t, err)
	}

	// The document removes its secret, so that an open of each path does not ask it.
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
// together when an expression that reads them can reach a plan. It also has the answer of
// an open that asks each path, and of the opens that ask one path. It is nil for no tree.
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

	// An open that takes one path more for one value of the secret can fail at the limit
	// for this value only.
	out["paths left"] = tree.paths.left
	out["open"] = openAnswer(tree, nil)
	for _, key := range []string{"m", "m.x", "m.x.y", "m.x.z"} {
		out["open "+key] = openAnswer(tree, map[string][]string{key: strings.Split(key, ".")})
	}

	return out
}

// openAnswer is the answer of an open of tree that asks the paths asked: the values, or
// the text of the refusal.
func openAnswer(tree *profileTree, asked map[string][]string) any {
	var (
		p Profile
		r openResolver
	)

	r.asked = asked

	leaves, err := r.selectPaths(tree, p)
	if err != nil {
		return err.Error()
	}

	return leaves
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

// TestAPlanSeesNothingOfAWriteSecret opens each combination of a few documents three
// times. The secret is a write secret and a never-store secret. It gives a null, a text
// and a map. A plan must see the same values each time, and each open must give the same
// answer and take the same number of paths from its budget.
func TestAPlanSeesNothingOfAWriteSecret(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		forms     []nullForm
		documents int
	}{
		"one secret":  {forms: nullForms(), documents: 4},
		"two secrets": {forms: twoSecretForms(), documents: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			total := 1
			for range tc.documents {
				total *= len(tc.forms)
			}

			for n := range total {
				forms := make([]nullForm, 0, tc.documents)

				for range tc.documents {
					forms = append(forms, tc.forms[n%len(tc.forms)])
					n /= len(tc.forms)
				}

				checkPlanViews(t, forms)
			}
		})
	}
}

// checkPlanViews opens forms in each shape of imports, with each value of the secret.
func checkPlanViews(t *testing.T, forms []nullForm) {
	t.Helper()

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

// TestARemovedValueLeavesARecord computes a value from a write secret under a key whose
// expression read a read secret and gave a null. Then it removes the value. The key has the
// mark of the write secret, which decided if the null stays. The null is gone.
func TestARemovedValueLeavesARecord(t *testing.T) {
	t.Parallel()

	null := varyingLeaf("m.x", nil, reachOf(AccessRead))
	gone := treeLeaf("m.x.y", "", false, everyJob())
	gone.value = nil

	tree := treeOf(t)

	for _, leaf := range []*mergeLeaf{null, varyingLeaf("m.x.y", "1", reachOf(AccessWrite)), gone} {
		var p Profile
		if err := tree.mergeLeaf(leaf, p); err != nil {
			t.Fatalf("mergeLeaf: %v", err)
		}
	}

	if m := marksAt(tree, "m"); m.reach.access(m.secret) != AccessWrite {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessWrite)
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

// TestAComputedValueReplacesTheMarksUnderIt replaces a map that depends on a read secret by
// a value that depends on a write secret. A value and a null both hide the old map.
func TestAComputedValueReplacesTheMarksUnderIt(t *testing.T) {
	t.Parallel()

	tree := mergeInOrder(t, varyingLeaf("m.x.y", "1", reachOf(AccessRead)),
		varyingLeaf("m.x", "2", reachOf(AccessWrite)))

	if m := marksAt(tree, "m"); m.reach.access(m.secret) != AccessWrite {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessWrite)
	}

	if tree.leafAt([]string{"m", "x", "y"}) != nil {
		t.Error("the value under the new one is still there")
	}
}

// TestARecordAboveJoinsTheMarks computes a value from a write secret at a path under a
// value that a read secret replaced. A read of the path between them has the marks of both.
func TestARecordAboveJoinsTheMarks(t *testing.T) {
	t.Parallel()

	// The second value removes the null, so that m.x has a record and no leaf.
	tree := mergeInOrder(t, varyingLeaf("m.x", nil, reachOf(AccessRead)),
		varyingLeaf("m.x.v", "3", reachOf(AccessRead)), varyingLeaf("m.x.y.z", "1", reachOf(AccessWrite)))

	if m := marksAt(tree, "m", "x", "y"); m.reach.access(m.secret) != AccessNone {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessNone)
	}

	for _, rec := range tree.root.appendRecords(nil, nil) {
		if len(rec.segments) == 2 && rec.marks.reach.access(rec.marks.secret) != AccessNone {
			t.Errorf("record of m.x: access %q, want %q", rec.marks.reach.access(rec.marks.secret), AccessNone)
		}
	}
}

// TestANeverStoreRecordCountsUnderItsPath asks paths at and under a record of a
// never-store value. A path with no value there can have one for another secret.
func TestANeverStoreRecordCountsUnderItsPath(t *testing.T) {
	t.Parallel()

	tree := treeOf(t, treeLeaf("k", "1", false, everyJob()), treeLeaf("m.v", "1", false, everyJob()))

	for path, marks := range map[string]leafMarks{
		"m":     {secret: true, never: true, reach: everyJob()},
		"m.x.y": {secret: true, never: false, reach: everyJob()},
	} {
		if err := tree.record(strings.Split(path, "."), marks); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	for path, want := range map[string]bool{
		"k": false, "none": false, "m": true, "m.none": true, "m.x": true, "m.x.y": true, "m.v": false,
	} {
		if got := tree.neverStoreAt(strings.Split(path, ".")); got != want {
			t.Errorf("never-store at %s = %t, want %t", path, got, want)
		}
	}
}

// TestATouchMarksTheRecordsUnderIt marks a path above a record that has no leaf.
func TestATouchMarksTheRecordsUnderIt(t *testing.T) {
	t.Parallel()

	tree, read := treeOf(t), leafMarks{secret: true, never: false, reach: reachOf(AccessRead)}
	if err := tree.record([]string{"m", "x"}, read); err != nil {
		t.Fatalf("record: %v", err)
	}

	tree.touch([]string{"m"}, leafMarks{secret: true, never: true, reach: reachOf(AccessWrite)})

	if m := marksAt(tree, "m"); !m.never || m.reach.access(m.secret) != AccessNone {
		t.Errorf("marks %+v, want the marks of both", m)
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
