package tfe_test

// The placement writes that overlap: two creates of one name, a reorder that
// runs while a create carries the placement it read, and a delete of a
// collection that a create or a rule names. All run over the real store, so
// the unique constraint, the foreign key and the audit chain decide.

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// concurrentFixture is a real store with the namespace acme, the collections
// payments and fallback, and two placement rules that both match the unit
// prod-eu: the rule stack "prod*" naming payments at position 1, and the rule
// stack "*-eu" naming fallback at position 2.
type concurrentFixture struct {
	store      *sqlite.Store
	ns         namespace.Namespace
	collection string
	fallback   string
	rule       collection.Rule
	catchAll   collection.Rule
	entry      audit.Entry
	placement  func(t *testing.T, name string) workspace.Placement
}

func newConcurrentFixture(t *testing.T) *concurrentFixture {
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

	ns := namespace.Namespace{
		CreatedAt: time.Unix(1, 0).UTC(), ID: namespace.NewID(), Name: "acme",
		PrimaryInstallation: "test-region",
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion:     1,
	}
	if createErr := store.CreateNamespace(ctx, ns); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	entry := audit.Entry{
		At: time.Unix(2, 0).UTC(), Namespace: "acme", Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "collection:create", Object: "acme/payments", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}

	collID := ident.NewID("col-")
	coll := collection.Collection{
		CreatedAt: time.Unix(1, 0).UTC(),
		ID:        collID,
		Ref:       collection.Ref{Namespace: "acme", Name: mustCollectionName(t, "payments")},
	}
	if createErr := store.CreateCollection(ctx, coll, ns.Fence(), entry); createErr != nil {
		t.Fatalf("create collection: %v", createErr)
	}

	altID := ident.NewID("col-")
	alt := collection.Collection{
		CreatedAt: time.Unix(1, 0).UTC(),
		ID:        altID,
		Ref:       collection.Ref{Namespace: "acme", Name: mustCollectionName(t, "fallback")},
	}
	if createErr := store.CreateCollection(ctx, alt, ns.Fence(), entry); createErr != nil {
		t.Fatalf("create collection: %v", createErr)
	}

	f := &concurrentFixture{
		store: store, ns: ns, collection: collID, fallback: altID, entry: entry,
		rule: collection.Rule{
			CreatedAt: time.Time{}, ID: "", Namespace: "", Tool: "", Project: "", Stack: "",
			CollectionID: "", CollectionName: "", CreatedBy: "", Position: 0,
		},
		catchAll: collection.Rule{
			CreatedAt: time.Time{}, ID: "", Namespace: "", Tool: "", Project: "", Stack: "",
			CollectionID: "", CollectionName: "", CreatedBy: "", Position: 0,
		},
		placement: nil,
	}

	now := time.Unix(2, 0).UTC()
	ruleEntry := entry
	ruleEntry.Action = "namespace:manage-placement-rules"
	ruleEntry.Object = "acme"

	f.rule = collection.Rule{
		CreatedAt: now, ID: ident.NewID("plr-"), Namespace: "acme", Tool: collection.ToolOpenTofu,
		Project: collection.Pattern("*"), Stack: collection.Pattern("prod*"),
		CollectionID: collID, CollectionName: "payments", CreatedBy: "tester", Position: 1,
	}
	if createErr := store.CreatePlacementRule(ctx, f.rule, ns.Fence(), ruleEntry); createErr != nil {
		t.Fatalf("create rule: %v", createErr)
	}

	f.catchAll = collection.Rule{
		CreatedAt: now, ID: ident.NewID("plr-"), Namespace: "acme", Tool: collection.ToolOpenTofu,
		Project: collection.Pattern("*"), Stack: collection.Pattern("*-eu"),
		CollectionID: altID, CollectionName: "fallback", CreatedBy: "tester", Position: 2,
	}
	if createErr := store.CreatePlacementRule(ctx, f.catchAll, ns.Fence(), ruleEntry); createErr != nil {
		t.Fatalf("create rule: %v", createErr)
	}

	f.placement = func(t *testing.T, name string) workspace.Placement {
		t.Helper()

		rules, err := store.ListPlacementRules(t.Context(), "acme")
		if err != nil {
			t.Fatalf("list rules: %v", err)
		}

		parsed, parseErr := workspace.ParseName(name)
		if parseErr != nil {
			t.Fatalf("parse name: %v", parseErr)
		}

		rule, ok := collection.FirstMatch(rules, collection.ToolOpenTofu, "*", parsed.String())
		if !ok {
			t.Fatalf("no rule places %s", name)
		}

		return workspace.Placement{
			Collection:   collection.Ref{Namespace: "acme", Name: rule.CollectionName},
			CollectionID: rule.CollectionID,
			Entry:        f.createEntry(t, name, rule),
		}
	}

	return f
}

// createEntry returns the audit entry of the placement of the workspace name
// by rule, as the adapter builds it.
func (f *concurrentFixture) createEntry(t *testing.T, name string, rule collection.Rule) audit.Entry {
	t.Helper()

	parsed, parseErr := workspace.ParseName(name)
	if parseErr != nil {
		t.Fatalf("parse name: %v", parseErr)
	}

	obj, err := tofuunit.Object(workspace.Ref{Namespace: "acme", Name: parsed})
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return audit.Entry{
		At: time.Unix(3, 0).UTC(), Namespace: "acme", Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "collection:create-unit", Object: obj.String(),
		Version: "from=none;to=" + rule.CollectionID + ";rule=" + rule.ID, ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// newWorkspaceRow returns the workspace ref of acme with the name name, as a
// create stores it.
func newWorkspaceRow(name workspace.Name) workspace.Workspace {
	now := time.Unix(3, 0).UTC()

	return workspace.Workspace{
		CreatedAt: now, UpdatedAt: now,
		Lock: workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
		LastRelease: workspace.Release{
			At: time.Time{}, LockID: "", Holder: "", By: "", Kind: "",
		},
		ID: workspace.ID("ws-" + name.String()), Ref: workspace.Ref{Namespace: "acme", Name: name},
		NamespaceID: "", InCollection: false,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		Revision:  1, Origin: identity.StateOrigin{Job: "", Commit: ""},
	}
}

// TestPlacementConcurrent proves that two creates of one name make one
// workspace and the other gets a conflict.
func TestPlacementConcurrent(t *testing.T) {
	t.Parallel()

	f := newConcurrentFixture(t)

	name, err := workspace.ParseName("prod-eu")
	if err != nil {
		t.Fatalf("parse name: %v", err)
	}

	placement := f.placement(t, name.String())

	const callers = 2

	errs := make([]error, callers)

	var start sync.WaitGroup
	var done sync.WaitGroup
	start.Add(1)

	for i := range callers {
		done.Add(1)

		go func(i int) {
			defer done.Done()

			start.Wait()

			errs[i] = f.store.CreateWorkspacePlaced(
				t.Context(), newWorkspaceRow(name), placement, f.ns.Fence(),
			)
		}(i)
	}

	start.Done()
	done.Wait()

	made, refused := 0, 0

	for i := range errs {
		switch {
		case errs[i] == nil:
			made++
		case errors.Is(errs[i], workspace.ErrAlreadyExists):
			refused++
		default:
			t.Fatalf("create %d = %v, want one win and one ErrAlreadyExists", i, errs[i])
		}
	}

	if made != 1 || refused != callers-1 {
		t.Fatalf("creates: %d made, %d refused, want 1 made and 1 refused", made, refused)
	}
}

// TestPlacementConcurrentReorder proves that a reorder that commits before
// the create places by the old order that the create read in its transaction.
func TestPlacementConcurrentReorder(t *testing.T) {
	t.Parallel()

	f := newConcurrentFixture(t)

	// The create reads the rules and gets the narrow rule prod*.
	placement := f.placement(t, "prod-eu")

	// The reorder moves the rule that names fallback to the front, so a
	// create that reads now would place prod-eu in fallback.
	euRule := f.catchAll
	euRule.Position = 1
	reorderErr := f.store.UpdatePlacementRule(t.Context(), euRule, f.ns.Fence(), f.ruleEntry("reorder"))
	if reorderErr != nil {
		t.Fatalf("reorder: %v", reorderErr)
	}

	name, err := workspace.ParseName("prod-eu")
	if err != nil {
		t.Fatalf("parse name: %v", err)
	}

	createErr := f.store.CreateWorkspacePlaced(t.Context(), newWorkspaceRow(name), placement, f.ns.Fence())
	if createErr != nil {
		t.Fatalf("create: %v", createErr)
	}

	// The old order places the unit: its collection is still payments,
	// and the audit entry names the narrow rule.
	_, getErr := f.store.GetWorkspace(t.Context(), workspace.Ref{Namespace: "acme", Name: name})
	if getErr != nil {
		t.Fatalf("read the workspace: %v", getErr)
	}

	of, ofErr := f.store.UnitCollection(t.Context(), collection.UnitRef{
		Namespace: "acme", Tool: workspace.InventoryTool, Name: name.String(),
	}, "")
	if ofErr != nil || of.Name.String() != "payments" {
		t.Fatalf("collection of the workspace = %s (%v), want payments", of.Name, ofErr)
	}

	if !strings.Contains(placement.Entry.Version, "rule="+f.rule.ID) {
		t.Fatalf("entry %q does not name the narrow rule %s", placement.Entry.Version, f.rule.ID)
	}
}

// TestPlacementConcurrentDelete proves that the delete of a collection that
// a unit names is refused, and the unit stays.
func TestPlacementConcurrentDelete(t *testing.T) {
	t.Parallel()

	f := newConcurrentFixture(t)

	name, err := workspace.ParseName("prod-eu")
	if err != nil {
		t.Fatalf("parse name: %v", err)
	}

	// The create lands first: the delete of a collection that a unit
	// names is refused, and the unit stays.
	placement := f.placement(t, name.String())
	createErr := f.store.CreateWorkspacePlaced(t.Context(), newWorkspaceRow(name), placement, f.ns.Fence())
	if createErr != nil {
		t.Fatalf("create: %v", createErr)
	}

	ref := collection.Ref{Namespace: "acme", Name: mustCollectionName(t, "payments")}
	delErr := f.store.DeleteCollection(t.Context(), ref, f.ns.Fence(), f.entry)
	if !errors.Is(delErr, collection.ErrNotEmpty) {
		t.Fatalf("delete of a collection with a unit = %v, want ErrNotEmpty", delErr)
	}

	_, getErr := f.store.GetWorkspace(t.Context(), workspace.Ref{Namespace: "acme", Name: name})
	if getErr != nil {
		t.Fatalf("read the workspace: %v", getErr)
	}
}

// TestPlacementConcurrentRuleDelete proves that the delete of a collection
// that a rule names is refused, so no rule comes to name a collection that
// is gone.
func TestPlacementConcurrentRuleDelete(t *testing.T) {
	t.Parallel()

	f := newConcurrentFixture(t)

	ref := collection.Ref{Namespace: "acme", Name: mustCollectionName(t, "payments")}
	err := f.store.DeleteCollection(t.Context(), ref, f.ns.Fence(), f.entry)
	if err == nil {
		t.Fatal("the delete of a collection that a rule names was stored")
	}

	rules, listErr := f.store.ListPlacementRules(t.Context(), "acme")
	if listErr != nil || len(rules) != 2 {
		t.Fatalf("rules after the refused delete = %d (%v), want both rules", len(rules), listErr)
	}
}

// ruleEntry returns the audit entry of one rule change.
func (f *concurrentFixture) ruleEntry(subject string) audit.Entry {
	e := f.entry
	e.Action = "namespace:manage-placement-rules"
	e.Object = "acme"
	e.Subject = subject

	return e
}
