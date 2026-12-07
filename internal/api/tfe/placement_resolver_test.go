package tfe_test

// The placement resolver over a real store: the rules of one namespace, the
// limits of a rule, the fence of a write, and the order of the list.

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// resolverFixture is a real store with two namespaces and the services over
// it: the placement service and the resolver of the TFE adapter.
type resolverFixture struct {
	store      *sqlite.Store
	placements *collection.PlacementService
	colsvc     *collection.Service
	resolver   tofuunit.PlacementRules
	fences     map[namespace.Name]namespace.Fence
}

// newResolverFixture opens a store and makes the namespaces acme and other.
func newResolverFixture(t *testing.T) *resolverFixture {
	t.Helper()

	ctx := t.Context()

	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	placements, err := collection.NewPlacementService(collection.PlacementConfig{
		Store: store, Namespaces: store, Now: nil,
	})
	if err != nil {
		t.Fatalf("placement service: %v", err)
	}

	colsvc, err := collection.NewService(collection.Config{Store: store, Namespaces: store, Now: nil})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	f := &resolverFixture{
		store: store, placements: placements, colsvc: colsvc, resolver: nil,
		fences: map[namespace.Name]namespace.Fence{},
	}

	for _, name := range []namespace.Name{"acme", "other"} {
		ns := namespace.Namespace{
			CreatedAt: time.Unix(1, 0).UTC(), ID: namespace.NewID(), Name: name,
			PrimaryInstallation: "test-region",
			Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
			FailoverVersion:     1,
		}
		if createErr := store.CreateNamespace(ctx, ns); createErr != nil {
			t.Fatalf("create namespace %s: %v", name, createErr)
		}

		f.fences[name] = ns.Fence()
	}

	f.resolver = tfe.NewPlacementResolver(f.placements, f.colsvc)

	return f
}

// entry is the audit entry of one rule change in acme.
func (f *resolverFixture) entry() audit.Entry {
	return audit.Entry{
		At: time.Unix(2, 0).UTC(), Namespace: "acme", Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "namespace:manage-placement-rules", Object: "acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// add makes the rule of acme that the arguments name, at the end of the list.
// Every rule of these tests holds the project *.
func (f *resolverFixture) add(t *testing.T, id, tool, stack, collID string) collection.Rule {
	t.Helper()

	projectPattern, err := collection.ParsePattern("*")
	if err != nil {
		t.Fatalf("parse project pattern: %v", err)
	}

	stackPattern, stackErr := collection.ParsePattern(stack)
	if stackErr != nil {
		t.Fatalf("parse pattern %q: %v", stack, stackErr)
	}

	rule, err := f.placements.Create(t.Context(), "acme", collection.RuleInput{
		Tool: tool, Project: projectPattern, Stack: stackPattern, CollectionID: collID, Position: 0,
	}, f.entry())
	if err != nil {
		t.Fatalf("create rule %s: %v", id, err)
	}

	if rule.ID == "" {
		t.Fatal("create rule answered no ID")
	}

	return rule
}

// collection is a collection of ns with the name name, and answers its ID.
func (f *resolverFixture) collection(t *testing.T, ns namespace.Name, name string) string {
	t.Helper()

	id := "col-" + ns.String() + "-" + name

	createEntry := audit.Entry{
		At: time.Unix(1, 0).UTC(), Namespace: ns, Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "collection:create", Object: ns.String() + "/" + name, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}

	err := f.store.CreateCollection(t.Context(), collection.Collection{
		CreatedAt: time.Unix(1, 0).UTC(), ID: id, Ref: collection.Ref{Namespace: ns, Name: mustCollectionName(t, name)},
	}, f.fences[ns], createEntry)
	if err != nil {
		t.Fatalf("create collection %s: %v", name, err)
	}

	return id
}

// TestPlacementResolver proves that hostile patterns are refused and that a
// valid pattern of 64 bytes is stored.
func TestPlacementResolver(t *testing.T) {
	t.Parallel()

	f := newResolverFixture(t)
	coll := f.collection(t, "acme", "payments")

	for name, pattern := range map[string]string{
		"a pattern of 65 bytes":  strings.Repeat("a", 65),
		"a control character":    "de\x01v",
		"a character not ASCII":  "dév",
		"five wildcards":         "*a*b*c*d*e",
		"two wildcards together": "a**b",
	} {
		_, err := collection.ParsePattern(pattern)
		if !errors.Is(err, collection.ErrInvalidPattern) {
			t.Errorf("%s: err = %v, want ErrInvalidPattern", name, err)
		}
	}

	rules, err := f.placements.List(t.Context(), "acme")
	if err != nil || len(rules) != 0 {
		t.Fatalf("rules after the refused patterns = %v (%v), want none", rules, err)
	}

	// The limit of the pattern length holds for the stack pattern too,
	// and a valid pattern of 64 bytes is stored.
	f.add(t, "plr-long", collection.ToolPulumi, strings.Repeat("a", 64), coll)
}

// TestPlacementResolverLimit proves that the 100th rule is stored and the
// 101st is refused.
func TestPlacementResolverLimit(t *testing.T) {
	t.Parallel()

	f := newResolverFixture(t)
	coll := f.collection(t, "acme", "payments")

	for i := range 100 {
		_, createErr := f.placements.Create(t.Context(), "acme", collection.RuleInput{
			Tool: collection.ToolPulumi, Project: collection.Pattern("*"),
			Stack:        collection.Pattern(fmt.Sprintf("s%03d", i)),
			CollectionID: coll, Position: 0,
		}, f.entry())
		if createErr != nil {
			t.Fatalf("create rule %d: %v", i+1, createErr)
		}
	}

	_, limitErr := f.placements.Create(t.Context(), "acme", collection.RuleInput{
		Tool: collection.ToolPulumi, Project: collection.Pattern("*"), Stack: collection.Pattern("one-too-many"),
		CollectionID: coll, Position: 0,
	}, f.entry())
	if !errors.Is(limitErr, collection.ErrTooManyPlacementRules) {
		t.Fatalf("the 101st rule = %v, want ErrTooManyPlacementRules", limitErr)
	}

	rules, err := f.placements.List(t.Context(), "acme")
	if err != nil || len(rules) != 100 {
		t.Fatalf("rules = %d (%v), want 100", len(rules), err)
	}
}

// TestPlacementResolverIsolation proves that a rule of another namespace
// places nothing, and that a project names only a collection of its own
// namespace.
func TestPlacementResolverIsolation(t *testing.T) {
	t.Parallel()

	f := newResolverFixture(t)
	coll := f.collection(t, "acme", "acme-coll")
	f.add(t, "plr-acme", collection.ToolOpenTofu, "*", coll)

	_, placeErr := f.placements.Place(t.Context(), "other", "pulumi", "shop", "dev")
	if !errors.Is(placeErr, collection.ErrNoPlacement) {
		t.Fatalf("place in other = %v, want ErrNoPlacement", placeErr)
	}

	// other holds the collection payments, and acme does not. For acme,
	// the project names no collection, so the catch-all rule places the
	// workspace, in the collection of the rule.
	f.collection(t, "other", "payments")

	placed, err := f.resolver.Place(t.Context(), "acme", "opentofu", "payments", "web")
	if err != nil {
		t.Fatalf("place in acme: %v", err)
	}
	if placed.CollectionName.String() != "acme-coll" {
		t.Fatalf(
			"the project of the other namespace placed the workspace in %q, want the collection of the rule",
			placed.CollectionName,
		)
	}

	// For other, the same project names its own collection, and no rule
	// is needed.
	placed, err = f.resolver.Place(t.Context(), "other", "opentofu", "payments", "web")
	if err != nil {
		t.Fatalf("place in other: %v", err)
	}
	if placed.CollectionName.String() != "payments" {
		t.Fatalf("the project placed the workspace in %q, want payments", placed.CollectionName)
	}
}

// TestPlacementResolverFence proves that a stale fence refuses the write.
func TestPlacementResolverFence(t *testing.T) {
	t.Parallel()

	f := newResolverFixture(t)
	coll := f.collection(t, "acme", "payments")
	rule := f.add(t, "plr-acme", collection.ToolPulumi, "*", coll)

	stale := f.fences["acme"]
	stale.FailoverVersion++

	err := f.store.UpdatePlacementRule(t.Context(), rule, stale, f.entry())
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("update with a stale fence = %v, want namespace.ErrFenced", err)
	}

	err = f.store.DeletePlacementRule(t.Context(), "acme", rule.ID, stale, f.entry())
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("delete with a stale fence = %v, want namespace.ErrFenced", err)
	}
}

// TestPlacementResolverOrder proves that the list shows the order of an
// update and a reorder.
func TestPlacementResolverOrder(t *testing.T) {
	t.Parallel()

	f := newResolverFixture(t)
	coll := f.collection(t, "acme", "payments")

	a := f.add(t, "plr-a", collection.ToolPulumi, "a*", coll)
	b := f.add(t, "plr-b", collection.ToolPulumi, "b*", coll)
	c := f.add(t, "plr-c", collection.ToolPulumi, "c*", coll)

	wantOrder(t, f, a.ID, b.ID, c.ID)

	// A PUT that moves b to the front reorders the list.
	b.Project = collection.Pattern("*")
	b.Stack = collection.Pattern("b*")
	b.Position = 1
	_, updateErr := f.placements.Update(t.Context(), "acme", b.ID, ruleInputOf(b), f.entry())
	if updateErr != nil {
		t.Fatalf("update rule b: %v", updateErr)
	}

	wantOrder(t, f, b.ID, a.ID, c.ID)

	// The first rule places, and the audit holds the entry of the
	// reorder with the rule and the actor.
	placed, err := f.placements.Place(t.Context(), "acme", "pulumi", "shop", "b-stack")
	if err != nil || placed.ID != b.ID {
		t.Fatalf("place = %+v (%v), want the rule %s", placed, err, b.ID)
	}

	f.wantRuleAudit(t, 4)
}

// wantOrder fails unless the rules of acme hold the IDs of want, in order.
func wantOrder(t *testing.T, f *resolverFixture, want ...string) {
	t.Helper()

	rules, err := f.placements.List(t.Context(), "acme")
	if err != nil {
		t.Fatalf("list rules: %v", err)
	}

	if len(rules) != len(want) {
		t.Fatalf("rules = %d, want %d", len(rules), len(want))
	}

	for i := range want {
		if rules[i].ID != want[i] || rules[i].Position != i+1 {
			t.Fatalf("rule %d = %s at %d, want %s at %d", i+1, rules[i].ID, rules[i].Position, want[i], i+1)
		}
	}
}

// wantRuleAudit fails unless the audit of acme holds n successful rule
// changes with the actor tester.
func (f *resolverFixture) wantRuleAudit(t *testing.T, n int) {
	t.Helper()

	list, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	changes := 0

	for i := range list.Entries {
		e := &list.Entries[i]
		if e.Action == string(identity.ActionNamespaceManagePlacementRules) && e.Outcome == audit.OutcomeSuccess &&
			e.Subject == "tester" {
			changes++
		}
	}

	if changes != n {
		t.Fatalf("rule changes in the audit = %d, want %d", changes, n)
	}
}

// ruleInput returns the input of an update that replaces r.
func ruleInputOf(r collection.Rule) collection.RuleInput {
	return collection.RuleInput{
		Tool: r.Tool, Project: r.Project, Stack: r.Stack, CollectionID: r.CollectionID, Position: r.Position,
	}
}
