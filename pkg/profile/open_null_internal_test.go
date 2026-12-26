package profile

import (
	"fmt"
	"reflect"
	"testing"
)

// nullForm is what one document says about the key m.x or m.x.y.
type nullForm struct {
	key      string
	value    any
	computed bool
}

// writeSecret is the value of a form that is a write secret itself.
const writeSecret = "secret"

// nullForms are the forms of one document: nothing, a plain value, a null, and an
// expression that reads the write secret, each at m.x and at m.x.y.
func nullForms() []nullForm {
	return []nullForm{
		{key: "", value: nil, computed: false},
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
// write secret that an expression reads.
func nullTree(t *testing.T, f nullForm, secret any, imports ...*profileTree) *profileTree {
	t.Helper()

	var (
		p Profile
		s Service
		r openResolver
	)

	s.evaluator = pathEvaluator{}
	r.svc, r.budget = &s, MaxResultBytes

	tree := newProfileTree()

	for _, src := range imports {
		if err := tree.merge(src, p); err != nil {
			t.Fatalf("merge: %v", err)
		}
	}

	own := newProfileTree()

	var templates []templateLeaf

	switch leaf := treeLeaf(f.key, "", false, everyJob()); {
	case f.key == "":
	case f.computed:
		templates = append(templates, templateLeaf{leaf: leaf, source: "${ values.w.s }"})
	default:
		leaf.value = f.value
		if f.value == writeSecret {
			leaf.secret, leaf.reach = true, reachOf(AccessWrite)
		}

		own.set(leaf)
	}

	if err := tree.merge(own, p); err != nil {
		t.Fatalf("merge: %v", err)
	}

	w := treeLeaf("w.s", "", true, reachOf(AccessWrite))
	w.value = secret
	tree.set(w)

	if err := r.computeTemplates(t.Context(), p, tree, templates); err != nil {
		t.Fatalf("computeTemplates: %v", err)
	}

	tree.remove("w.s")

	return tree
}

// planView is what a plan sees of tree: each value that it can get, and the map m when
// an expression that reads m can reach a plan.
func planView(tree *profileTree) map[string]any {
	out := map[string]any{}

	for _, leaf := range tree.leaves {
		if leaf.reach.plan {
			out[leaf.key] = leaf.value
		}
	}

	if tree.marksOf([]string{"m"}).reach.plan {
		out["the map m"] = tree.toMap()["m"]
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

	tree := newProfileTree()
	for _, f := range forms {
		tree = nullTree(t, f, secret, tree)
	}

	return planView(tree)
}

// TestAPlanSeesNothingOfAWriteSecret opens each combination of four documents two
// times. The write secret gives a null the first time and a value the second time. A
// plan must see the same values both times.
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

		if null, value := openBeside(t, forms, nil), openBeside(t, forms, "2"); !reflect.DeepEqual(null, value) {
			t.Errorf("imports %s: a plan sees %v and %v", fmt.Sprint(forms), null, value)
		}

		if null, value := openChain(t, forms, nil), openChain(t, forms, "2"); !reflect.DeepEqual(null, value) {
			t.Errorf("chain %s: a plan sees %v and %v", fmt.Sprint(forms), null, value)
		}
	}
}

// TestAPlainValueForgetsANull replaces a key whose expression gave a null. The value
// tells nothing about the expression, so it has no mark.
func TestAPlainValueForgetsANull(t *testing.T) {
	t.Parallel()

	null := nullTree(t, nullForm{key: "m.x", value: nil, computed: true}, nil)

	for f, ref := range map[nullForm][]string{
		{key: "m.x", value: "1", computed: false}:   {"m"},
		{key: "m.x", value: nil, computed: false}:   {"m"},
		{key: "m.x.y", value: "1", computed: false}: {"m", "x", "y"},
	} {
		if m := nullTree(t, f, nil, null).marksOf(ref); m.secret || m.reach != everyJob() {
			t.Errorf("%v: %v has the marks of a value that the profile replaced", f, ref)
		}
	}
}

// TestAReplacedNullJoinsTheMarks puts a write secret under a key whose expression read a
// read secret and gave a null. The key without the write secret has the marks of both.
func TestAReplacedNullJoinsTheMarks(t *testing.T) {
	t.Parallel()

	tree := newProfileTree()
	tree.keepMarks(treeLeaf("m.x", "", true, reachOf(AccessRead)))

	below := treeLeaf("m.x.y", "1", true, reachOf(AccessWrite))
	var p Profile
	if err := tree.replaceLeaf(below, p); err != nil {
		t.Fatalf("replaceLeaf: %v", err)
	}

	if err := tree.removeLeaf(below, p); err != nil {
		t.Fatalf("removeLeaf: %v", err)
	}

	if m := tree.marksOf([]string{"m"}); m.reach.access(m.secret) != AccessNone {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessNone)
	}
}
