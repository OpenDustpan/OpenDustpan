package profile

import (
	"context"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/secret"
)

// noValue is the text for which pathEvaluator gives null, as an expression with a
// condition can do.
const noValue = "no value"

// pathEvaluator knows only expressions that are one dotted path.
type pathEvaluator struct{}

func (pathEvaluator) Reads(source string) ([][]string, error) {
	return [][]string{strings.Split(strings.TrimSpace(source), ".")[1:]}, nil
}

func (pathEvaluator) Check(context.Context, string) error { return nil }

func (e pathEvaluator) Eval(_ context.Context, source string, values map[string]any) (Evaluation, error) {
	refs, err := e.Reads(source)
	if err != nil {
		return Evaluation{}, err
	}

	var current any = values

	for _, seg := range refs[0] {
		next, ok := current.(map[string]any)
		if !ok {
			return Evaluation{}, ErrReference
		}

		if current, ok = next[seg]; !ok {
			return Evaluation{}, ErrReference
		}
	}

	if current == noValue {
		current = nil
	}

	return Evaluation{Value: current, Kind: EvalString}, nil
}

// treeLeaf returns a leaf at the dotted path key.
func treeLeaf(key, value string, isSecret bool, r reach) *mergeLeaf {
	return &mergeLeaf{
		segments: strings.Split(key, "."), key: key, value: value, secret: isSecret, never: false,
		reach: r, computed: false, optional: false, final: false, from: "", fromRev: 0, fromName: "",
	}
}

// varyingLeaf returns a leaf at the dotted path key whose secret decides if it has a
// value, as for an expression.
func varyingLeaf(key string, value any, r reach) *mergeLeaf {
	leaf := treeLeaf(key, "", true, r)
	leaf.value, leaf.computed = value, true

	return leaf
}

// treeOf returns a tree with leaves.
func treeOf(t *testing.T, leaves ...*mergeLeaf) *profileTree {
	t.Helper()

	tree := newProfileTree(&pathBudget{left: MaxOpenPaths, text: MaxOpenPathBytes})

	for _, leaf := range leaves {
		if _, err := tree.set(leaf); err != nil {
			t.Fatalf("set: %v", err)
		}
	}

	return tree
}

// marksAt returns the marks of a read of ref in tree.
func marksAt(tree *profileTree, ref ...string) leafMarks {
	marks := noMarks()
	tree.read(ref, &marks)

	return marks
}

// TestOpenKeepsTheAccessOfEachRead computes expressions in the tree of an open. A path
// under the value of another expression keeps the access of the secret.
func TestOpenKeepsTheAccessOfEachRead(t *testing.T) {
	t.Parallel()

	var (
		p Profile
		s Service
		r openResolver
	)

	s.evaluator = pathEvaluator{}
	r.svc, r.budget = &s, MaxResultBytes

	imported := treeOf(t, treeLeaf("g.k", "secret-a", true, reachOf(AccessWrite)))

	merged := treeOf(t, treeLeaf("r", "secret-b", true, reachOf(AccessRead)),
		treeLeaf("plain", "eu", false, reachOf("")))
	if err := merged.merge(t.Context(), imported, p); err != nil {
		t.Fatalf("merge: %v", err)
	}

	templates := make([]templateLeaf, 0, 4)
	for _, tmpl := range [][2]string{
		{"m", "${ values.g }"},
		{"x", "${ values.m.k }"},
		{"both", "${ values.r } ${ values.x }"},
		{"copy", "${ values.plain }"},
	} {
		templates = append(templates, templateLeaf{leaf: *treeLeaf(tmpl[0], "", false, everyJob()), source: tmpl[1]})
	}

	if err := r.computeTemplates(t.Context(), p, merged, templates); err != nil {
		t.Fatalf("computeTemplates: %v", err)
	}

	for key, want := range map[string]string{
		"g.k": AccessWrite, "r": AccessRead, "plain": "",
		"m": AccessWrite, "x": AccessWrite, "both": AccessNone, "copy": "",
	} {
		leaf := merged.leafAt(strings.Split(key, "."))
		if leaf == nil {
			t.Errorf("%s: no value", key)

			continue
		}

		if got := leaf.reach.access(leaf.secret); got != want || leaf.secret != (want != "") {
			t.Errorf("%s: access %q, secret %t, want access %q", key, got, leaf.secret, want)
		}
	}
}

// TestOpenKeepsTheMarksOfANull computes an expression that reads a secret and gives
// null. The key goes away, and a reader of the map keeps the marks, also through an
// import.
func TestOpenKeepsTheMarksOfANull(t *testing.T) {
	t.Parallel()

	var (
		p Profile
		s Service
		r openResolver
	)

	s.evaluator = pathEvaluator{}
	r.svc, r.budget = &s, MaxResultBytes

	nothing := treeLeaf("w.none", noValue, true, reachOf(AccessWrite))
	imported := treeOf(t, nothing, treeLeaf("g.z", "1", false, everyJob()))

	err := r.computeTemplates(t.Context(), p, imported, []templateLeaf{
		{leaf: *treeLeaf("g.x", "", false, everyJob()), source: "${ values.w.none }"},
	})
	if err != nil {
		t.Fatalf("computeTemplates: %v", err)
	}

	merged := treeOf(t)

	for range 2 {
		if err = merged.merge(t.Context(), imported, p); err != nil {
			t.Fatalf("merge: %v", err)
		}
	}

	if records := merged.root.appendRecords(nil, nil); len(records) != 0 {
		t.Errorf("%d records after two merges of one import, want none: the null has the marks", len(records))
	}

	for _, ref := range [][]string{{}, {"g"}, {"g", "x"}} {
		if m := marksAt(merged, ref...); !m.secret || m.reach.access(m.secret) != AccessWrite {
			t.Errorf("%v: secret %t, access %q, want a write secret", ref, m.secret, m.reach.access(m.secret))
		}
	}

	if m := marksAt(merged, "g", "z"); m.secret || m.reach != everyJob() {
		t.Error("the marks reach a value beside the null")
	}
}

// TestASecondNullReplacesTheFirst merges two profiles whose expressions give null for one
// key. The second one decides alone if the key has a value.
func TestASecondNullReplacesTheFirst(t *testing.T) {
	t.Parallel()

	tree := treeOf(t)

	for _, access := range []string{AccessRead, AccessWrite} {
		var p Profile
		if err := tree.mergeLeaf(varyingLeaf("g.x", nil, reachOf(access)), p); err != nil {
			t.Fatalf("mergeLeaf: %v", err)
		}
	}

	if m := marksAt(tree, "g"); m.reach.access(m.secret) != AccessWrite {
		t.Errorf("access %q, want %q", m.reach.access(m.secret), AccessWrite)
	}
}

// TestMarksOfAKeyWithAZeroByte reads m beside the key "m, zero byte, q".
func TestMarksOfAKeyWithAZeroByte(t *testing.T) {
	t.Parallel()

	odd := treeLeaf("odd", "x", true, reachOf(AccessWrite))
	odd.segments = []string{"m\x00q"}

	if m := marksAt(treeOf(t, odd), "m"); m.secret {
		t.Error("the marks of another key count")
	}
}

// TestReachStartsAtNoJob shows that a value whose reach nobody set goes to no job.
func TestReachStartsAtNoJob(t *testing.T) {
	t.Parallel()

	var zero reach
	if got := zero.access(false); got != AccessNone {
		t.Errorf("access = %q, want %q", got, AccessNone)
	}
}

// plainSealer gives back each text as it is.
type plainSealer struct{}

func (plainSealer) Encrypt(_ context.Context, _ secret.Scope, texts [][]byte) ([][]byte, error) {
	return texts, nil
}

func (plainSealer) Decrypt(_ context.Context, _ secret.Scope, texts [][]byte) ([][]byte, error) {
	return texts, nil
}

// TestOpenTakesTheAccessOfEachEntry reads the entries of a document for an open.
func TestOpenTakesTheAccessOfEachEntry(t *testing.T) {
	t.Parallel()

	doc, err := ParseDocument([]byte("schemaVersion: 1\nvalues:\n  w: { $sealed: eA==, $access: write }\n" +
		"  r: { $sealed: eA==, $access: read }\n  d: { $sealed: eA== }\n  p: 1\n"))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}

	var (
		p Profile
		s Service
		r openResolver
	)

	p.ID, s.sealer = "prf-1", plainSealer{}
	r.svc, r.ns = &s, "acme"
	r.paths = pathBudget{left: MaxOpenPaths, text: MaxOpenPathBytes}

	own, _, err := r.ownLeaves(t.Context(), p, 1, doc)
	if err != nil {
		t.Fatalf("ownLeaves: %v", err)
	}

	for key, want := range map[string]string{"w": AccessWrite, "r": AccessRead, "d": AccessDefault, "p": ""} {
		leaf := own.leafAt([]string{key})
		if leaf == nil {
			t.Errorf("%s: no value", key)

			continue
		}

		if got := leaf.reach.access(leaf.secret); got != want {
			t.Errorf("%s: access %q, want %q", key, got, want)
		}
	}
}
