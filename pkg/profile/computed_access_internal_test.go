package profile

import (
	"context"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/secret"
)

// pathEvaluator knows only expressions that are one dotted path.
type pathEvaluator struct{}

func (pathEvaluator) Reads(source string) ([][]string, error) {
	return [][]string{strings.Split(strings.TrimSpace(source), ".")[1:]}, nil
}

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

		current = next[seg]
	}

	return Evaluation{Value: current, Kind: EvalString}, nil
}

// treeLeaf returns a leaf at the dotted path key.
func treeLeaf(key, value string, isSecret bool, r reach) mergeLeaf {
	return mergeLeaf{
		segments: strings.Split(key, "."), key: key, value: value, secret: isSecret, never: false,
		reach: r, final: false, from: "", fromName: "",
	}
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

	imported := newProfileTree()
	imported.set(treeLeaf("g.k", "secret-a", true, reachOf(AccessWrite)))

	merged := newProfileTree()
	if err := merged.merge(imported, p); err != nil {
		t.Fatalf("merge: %v", err)
	}

	merged.set(treeLeaf("r", "secret-b", true, reachOf(AccessRead)))
	merged.set(treeLeaf("plain", "eu", false, reachOf("")))

	templates := make([]templateLeaf, 0, 4)
	for _, tmpl := range [][2]string{
		{"m", "${ values.g }"},
		{"x", "${ values.m.k }"},
		{"both", "${ values.r } ${ values.x }"},
		{"copy", "${ values.plain }"},
	} {
		templates = append(templates, templateLeaf{leaf: treeLeaf(tmpl[0], "", false, everyJob()), source: tmpl[1]})
	}

	if err := r.computeTemplates(t.Context(), p, merged, templates); err != nil {
		t.Fatalf("computeTemplates: %v", err)
	}

	for key, want := range map[string]string{
		"g.k": AccessWrite, "r": AccessRead, "plain": "",
		"m": AccessWrite, "x": AccessWrite, "both": AccessNone, "copy": "",
	} {
		leaf := merged.leaves[merged.byKey[key]]
		if got := leaf.reach.access(leaf.secret); got != want || leaf.secret != (want != "") {
			t.Errorf("%s: access %q, secret %t, want access %q", key, got, leaf.secret, want)
		}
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

	own, _, err := r.ownLeaves(t.Context(), p, doc)
	if err != nil {
		t.Fatalf("ownLeaves: %v", err)
	}

	for key, want := range map[string]string{"w": AccessWrite, "r": AccessRead, "d": AccessDefault, "p": ""} {
		leaf := own.leaves[own.byKey[key]]
		if got := leaf.reach.access(leaf.secret); got != want {
			t.Errorf("%s: access %q, want %q", key, got, want)
		}
	}
}
