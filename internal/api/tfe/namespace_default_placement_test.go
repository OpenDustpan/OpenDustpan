package tfe_test

// The default placement of a new namespace: the namespace create route stores
// a collection named default and a catch-all placement rule per tool in the
// transaction that makes the namespace, unless the request opts out (ADR 51,
// decision 4, with the owner decision of 13 Nov 2026). The tests here run
// over the real store, so a rollback leaves nothing behind.

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// defaultFixture is a real store with the access service and the placement
// service over it, and the entry of a namespace create.
type defaultFixture struct {
	store      *sqlite.Store
	access     *access.Service
	placements *collection.PlacementService
	entry      audit.Entry
}

func newDefaultFixture(t *testing.T) *defaultFixture {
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

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store: store, Callers: store, Collections: nil, Units: store, Principals: store,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	svc, err := access.NewService(access.ServiceConfig{
		Store: store, Directory: store, Namespaces: store, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil, Settings: nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: nil, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	placements, err := collection.NewPlacementService(collection.PlacementConfig{
		Store: store, Namespaces: store, Now: nil,
	})
	if err != nil {
		t.Fatalf("placement service: %v", err)
	}

	return defaultFixtureOf(t, store, svc, placements)
}

func defaultFixtureOf(
	t *testing.T, store *sqlite.Store, svc *access.Service, placements *collection.PlacementService,
) *defaultFixture {
	t.Helper()

	entry := audit.Entry{
		At: time.Unix(1, 0).UTC(), Namespace: audit.ServerScope, Subject: "tester", IDPSubject: "",
		TokenID: "", Action: "server:create-namespace", Object: "namespace:acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}

	return &defaultFixture{store: store, access: svc, placements: placements, entry: entry}
}

// creator is the bootstrap admin that makes a namespace: it holds every
// action and has no stored principal, so it gets no creator grant.
func creator() identity.Principal {
	return identity.Principal{
		Subject: "tester", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

// newNamespace is the namespace that a create stores.
func newNamespace(name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: time.Unix(2, 0).UTC(), ID: namespace.NewID(), Name: name,
		PrimaryInstallation: "test-region",
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion:     1,
	}
}

// wantDefaultCollection fails unless the namespace holds exactly the
// collection default, and answers its stable ID.
func (f *defaultFixture) wantDefaultCollection(t *testing.T) string {
	t.Helper()

	all, err := f.store.ListCollections(t.Context(), "acme")
	if err != nil {
		t.Fatalf("list collections: %v", err)
	}

	if len(all) != 1 || all[0].Ref.Name.String() != "default" || !strings.HasPrefix(all[0].ID, "col-") {
		t.Fatalf("collections = %v, want the one collection default with a col- ID", all)
	}

	return all[0].ID
}

// wantCatchAllRules fails unless the namespace holds one catch-all rule per
// tool and each rule names the collection ID.
func (f *defaultFixture) wantCatchAllRules(t *testing.T, collectionID string) {
	t.Helper()

	rules, err := f.placements.List(t.Context(), "acme")
	if err != nil {
		t.Fatalf("list placement rules: %v", err)
	}

	if len(rules) != 2 {
		t.Fatalf("rules = %d, want one catch-all per tool", len(rules))
	}

	for i, want := range []struct {
		tool   string
		ruleID string
	}{
		{"pulumi", "plr-default-pulumi"}, {"opentofu", "plr-default-opentofu"},
	} {
		r := rules[i]
		if r.Tool != want.tool || r.Project.String() != "*" || r.Stack.String() != "*" ||
			r.CollectionID != collectionID || r.Position != i+1 || r.CreatedBy != "@server" {
			t.Errorf("rule %d = %+v, want the %s catch-all naming %s", i+1, r, want.tool, collectionID)
		}
	}
}

// TestNamespaceDefaultPlacement proves that a namespace create stores the
// default collection and the catch-all rules with their audit entries, and
// that the rules place a new stack in the default.
func TestNamespaceDefaultPlacement(t *testing.T) {
	t.Parallel()

	f := newDefaultFixture(t)

	_, createErr := f.access.CreateNamespace(
		t.Context(), f.entry, creator(), newNamespace("acme"), access.CreateOptions{DefaultPlacement: true},
	)
	if createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	id := f.wantDefaultCollection(t)
	f.wantCatchAllRules(t, id)

	// The rules place a new stack and a new workspace in the default.
	rule, err := f.placements.Place(t.Context(), "acme", "pulumi", "shop", "dev")
	if err != nil || rule.CollectionID != id {
		t.Fatalf("place stack: rule %+v (%v), want the default collection %s", rule, err, id)
	}

	f.wantDefaultAudit(t)
}

// TestNamespaceDefaultOptOut proves that the opt-out stores neither the
// collection nor the rules.
func TestNamespaceDefaultOptOut(t *testing.T) {
	t.Parallel()

	f := newDefaultFixture(t)

	_, createErr := f.access.CreateNamespace(
		t.Context(),
		f.entry,
		creator(),
		newNamespace("acme"),
		access.CreateOptions{DefaultPlacement: false},
	)
	if createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	all, err := f.store.ListCollections(t.Context(), "acme")
	if err != nil || len(all) != 0 {
		t.Fatalf("collections = %v (%v), want none", all, err)
	}

	rules, err := f.placements.List(t.Context(), "acme")
	if err != nil || len(rules) != 0 {
		t.Fatalf("rules = %v (%v), want none", rules, err)
	}
}

// TestNamespaceDefaultRollback proves that a failed store of the rule leaves
// no namespace, collection or rule.
func TestNamespaceDefaultRollback(t *testing.T) {
	t.Parallel()

	f := newDefaultFixture(t)

	ns := newNamespace("acme")
	now := time.Unix(2, 0).UTC()
	broken := &access.NamespaceDefault{
		Collection: collection.Collection{
			CreatedAt: now, ID: ident.NewID("col-"),
			Ref: collection.Ref{Namespace: ns.Name, Name: mustCollectionName(t, "default")},
		},
		// The rule names another collection ID, so its insert breaks the
		// foreign key after the namespace and the collection are in.
		Rules: []collection.Rule{{
			CreatedAt: now, ID: ident.NewID("plr-"), Namespace: ns.Name, Tool: collection.ToolPulumi,
			Project: "*", Stack: "*", CollectionID: ident.NewID("col-"), CollectionName: "default",
			CreatedBy: "@server", Position: 1,
		}},
		Entry: f.entry,
	}

	err := f.store.CreateNamespaceWithGrants(t.Context(), ns, nil, broken, f.entry)
	if err == nil {
		t.Fatal("a default whose rule names another collection was stored")
	}

	_, nsErr := f.store.GetNamespace(t.Context(), "acme")
	if !errors.Is(nsErr, namespace.ErrNotFound) {
		t.Fatalf("namespace after the failed create = %v, want ErrNotFound", nsErr)
	}

	all, listErr := f.store.ListCollections(t.Context(), "acme")
	if listErr != nil || len(all) != 0 {
		t.Fatalf("collections after the failed create = %v (%v), want none", all, listErr)
	}
}

// wantDefaultAudit fails unless the namespace audit holds the entry of the
// collection and one for each rule.
func (f *defaultFixture) wantDefaultAudit(t *testing.T) {
	t.Helper()

	list, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	creates, ruleChanges := 0, 0

	for i := range list.Entries {
		e := &list.Entries[i]
		switch {
		case e.Outcome == audit.OutcomeSuccess && e.Action == string(identity.ActionCollectionCreate):
			creates++
		case e.Outcome == audit.OutcomeSuccess &&
			e.Action == string(identity.ActionNamespaceManagePlacementRules):
			ruleChanges++
		default:
		}
	}

	if creates != 1 || ruleChanges != 2 {
		t.Fatalf("audit of the default = %d collection entries and %d rule entries, want 1 and 2", creates, ruleChanges)
	}
}

func mustCollectionName(t *testing.T, s string) collection.Name {
	t.Helper()

	name, err := collection.ParseName(s)
	if err != nil {
		t.Fatalf("parse collection name: %v", err)
	}

	return name
}
