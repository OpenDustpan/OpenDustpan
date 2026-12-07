package tfe_test

// Hostile cases for each guard of the placement resolver, sent straight to the
// resolver with fake ports, as if every other layer failed.

import (
	"context"
	"errors"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errResolverStoreDown = errors.New("store down")

// placeWith asks a resolver over rules and cols to place the workspace ws1 of
// project, and stops the test when there is no resolver.
func placeWith(
	t *testing.T, rules *fakeRules, cols *fakeCollections, project string,
) (collection.Rule, error) {
	t.Helper()

	resolver := tfe.NewPlacementResolver(rules, cols)
	if resolver == nil {
		t.Fatal("NewPlacementResolver = nil, want a resolver")
	}

	return resolver.Place(t.Context(), "acme", collection.ToolOpenTofu, project, "ws1")
}

// newFakeRules returns fake rules that answer every Place with the rule
// rule-1 of the collection col-rule.
func newFakeRules() *fakeRules {
	var r collection.Rule

	r.ID = "rule-1"
	r.CollectionID = "col-rule"

	var f fakeRules

	f.rule = r

	return &f
}

// newFakeCollections returns a fake that answers CollectionID with id, found
// and err.
func newFakeCollections(id string, found bool, err error) *fakeCollections {
	var f fakeCollections

	f.id, f.found, f.err = id, found, err

	return &f
}

// fakeRules answers every Place with one fixed rule and counts the calls.
type fakeRules struct {
	mu    sync.Mutex
	calls int
	rule  collection.Rule
}

func (f *fakeRules) Place(
	_ context.Context, _ namespace.Name, _, _, _ string,
) (collection.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++

	return f.rule, nil
}

func (f *fakeRules) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

// fakeCollections answers CollectionID with a fixed result and counts the
// calls.
type fakeCollections struct {
	mu    sync.Mutex
	calls int
	id    string
	found bool
	err   error
}

func (f *fakeCollections) CollectionID(context.Context, identity.Object) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++

	return f.id, f.found, f.err
}

func (*fakeCollections) CollectionOf(context.Context, identity.Object) (string, bool, error) {
	return "", false, nil
}

func (f *fakeCollections) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

// TestPlacementResolverStoreErrorRefuses proves that a store error on the read
// of the project collection refuses the placement. The rules must not place
// the workspace, because the store could not say whether the project names a
// collection.
func TestPlacementResolverStoreErrorRefuses(t *testing.T) {
	t.Parallel()

	rules := newFakeRules()
	cols := newFakeCollections("", false, errResolverStoreDown)
	_, err := placeWith(t, rules, cols, "payments")
	if !errors.Is(err, errResolverStoreDown) {
		t.Fatalf("Place with a store error = %v, want the store error", err)
	}

	if n := rules.count(); n != 0 {
		t.Fatalf("the rules placed the workspace %d times after a store error, want 0", n)
	}
}

// TestPlacementResolverProjectGuards sends hostile projects to the resolver.
// Each case must reach the rules, and the cases that fail the boundary check
// must not reach the store read.
func TestPlacementResolverProjectGuards(t *testing.T) {
	t.Parallel()

	const validID = "0123456789abcdef0123456789abcdef"

	tests := []struct {
		name      string
		project   string
		id        string
		found     bool
		wantReads int
	}{
		{name: "an empty project", project: "", id: validID, found: true, wantReads: 0},
		{name: "the any-project pattern", project: "*", id: validID, found: true, wantReads: 0},
		{name: "a name with a slash", project: "a/b", id: validID, found: true, wantReads: 0},
		{name: "a name with a control character", project: "pay\x01ments", id: validID, found: true, wantReads: 0},
		{name: "a name of 300 characters", project: string(make([]byte, 300)), id: validID, found: true, wantReads: 0},
		{name: "a collection that does not exist", project: "payments", id: "", found: false, wantReads: 1},
		{name: "a stored ID that is not valid", project: "payments", id: "../x", found: true, wantReads: 1},
		{name: "a stored empty ID", project: "payments", id: "", found: true, wantReads: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rules := newFakeRules()
			cols := newFakeCollections(tc.id, tc.found, nil)
			got, err := placeWith(t, rules, cols, tc.project)
			if err != nil {
				t.Fatalf("Place = %v, want the rules to place it", err)
			}

			if got.ID != "rule-1" {
				t.Fatalf("placement rule = %q, want the rule of the rules (rule-1)", got.ID)
			}

			if n := rules.count(); n != 1 {
				t.Fatalf("rules called %d times, want 1", n)
			}

			if n := cols.count(); n != tc.wantReads {
				t.Fatalf("store reads = %d, want %d", n, tc.wantReads)
			}
		})
	}
}
