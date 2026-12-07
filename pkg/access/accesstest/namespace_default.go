package accesstest

// Conformance cases of the namespace default: the collection and the
// catch-all placement rules that a store writes in the transaction that
// makes a namespace.

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	defaultCollectionID = "col-0123456789abcdef"
	defaultReason       = "default placement of a new namespace"
)

func namespaceDefaultCases() []struct {
	test func(t *testing.T, s access.Store)
	name string
} {
	return []struct {
		test func(t *testing.T, s access.Store)
		name string
	}{
		{
			name: "namespace default: collection, rules and entries commit with the namespace",
			test: testNamespaceDefaultStored,
		},
		{name: "namespace default: a failed rule rolls the namespace back", test: testNamespaceDefaultRollback},
		{name: "namespace default: a collection ID that is not valid is refused", test: testNamespaceDefaultBadID},
		{name: "namespace default: a rule that is not valid is refused", test: testNamespaceDefaultBadRule},
		{
			name: "namespace default: an entry that is not in the scope @server is refused",
			test: testNamespaceDefaultBadEntry,
		},
		{
			name: "namespace default: a collection of another namespace is refused",
			test: testNamespaceDefaultCollectionOwner,
		},
		{name: "namespace default: a rule of another namespace is refused", test: testNamespaceDefaultRuleOwner},
		{
			name: "namespace default: a rule that names another collection is refused",
			test: testNamespaceDefaultRuleCollection,
		},
	}
}

// newNamespaceDefault builds a valid default for ns: one collection and one
// catch-all rule for each tool.
func newNamespaceDefault(ns namespace.Name) *access.NamespaceDefault {
	e := entry()
	e.Object = "namespace:" + ns.String()
	e.Reason = defaultReason

	name, err := collection.ParseName("default")
	if err != nil {
		panic(err)
	}

	star, err := collection.ParsePattern("*")
	if err != nil {
		panic(err)
	}

	d := &access.NamespaceDefault{
		Collection: collection.Collection{
			CreatedAt: at(1), ID: defaultCollectionID, Ref: collection.Ref{Namespace: ns, Name: name},
		},
		Entry: e,
		Rules: nil,
	}

	for i, tool := range collection.PlacementTools() {
		d.Rules = append(d.Rules, collection.Rule{
			CreatedAt: at(1), ID: "plr-" + tool, Namespace: ns, Tool: tool, Project: star, Stack: star,
			CollectionID: defaultCollectionID, CollectionName: name, CreatedBy: "@server", Position: i + 1,
		})
	}

	return d
}

// wantNoNamespaceDefault checks that a refused default left nothing: no
// namespace, no collection and no rule.
func wantNoNamespaceDefault(t *testing.T, s access.Store, ns namespace.Name) {
	t.Helper()

	if nss, ok := s.(namespace.Store); ok {
		if _, err := nss.GetNamespace(t.Context(), ns); !errors.Is(err, namespace.ErrNotFound) {
			t.Fatalf("namespace after a refused default = %v, want namespace.ErrNotFound", err)
		}
	}

	if cols, ok := s.(collection.Store); ok {
		list, err := cols.ListCollections(t.Context(), ns)
		if err != nil || len(list) != 0 {
			t.Fatalf("collections after a refused default = %v, %v, want none", list, err)
		}
	}

	if rules, ok := s.(collection.PlacementStore); ok {
		list, err := rules.ListPlacementRules(t.Context(), ns)
		if err != nil || len(list) != 0 {
			t.Fatalf("rules after a refused default = %v, %v, want none", list, err)
		}
	}
}

func testNamespaceDefaultStored(t *testing.T, s access.Store) {
	t.Helper()

	ns := newNamespace("acme")
	d := newNamespaceDefault(ns.Name)

	if err := s.CreateNamespaceWithGrants(t.Context(), ns, nil, d, d.Entry); err != nil {
		t.Fatalf("create namespace with a default: %v", err)
	}

	wantDefaultCollection(t, s, d)
	wantDefaultRules(t, s, ns.Name, d)
	wantDefaultEntries(t, s, ns.Name, d)
}

func wantDefaultCollection(t *testing.T, s access.Store, d *access.NamespaceDefault) {
	t.Helper()

	cols, ok := s.(collection.Store)
	if !ok {
		return
	}

	got, err := cols.GetCollection(t.Context(), d.Collection.Ref)
	if err != nil || got.ID != d.Collection.ID {
		t.Fatalf("default collection = %+v, %v, want the ID %q", got, err, d.Collection.ID)
	}
}

func wantDefaultRules(t *testing.T, s access.Store, ns namespace.Name, d *access.NamespaceDefault) {
	t.Helper()

	rules, ok := s.(collection.PlacementStore)
	if !ok {
		return
	}

	list, err := rules.ListPlacementRules(t.Context(), ns)
	if err != nil || len(list) != len(d.Rules) {
		t.Fatalf("default rules = %v, %v, want %d", list, err, len(d.Rules))
	}

	for i := range list {
		if list[i].ID != d.Rules[i].ID || list[i].CollectionID != d.Collection.ID || list[i].CreatedBy != "@server" {
			t.Fatalf("rule %d = %+v, want %+v", i, list[i], d.Rules[i])
		}
	}
}

func wantDefaultEntries(t *testing.T, s access.Store, ns namespace.Name, d *access.NamespaceDefault) {
	t.Helper()

	log, ok := s.(audit.Store)
	if !ok {
		return
	}

	listing, err := log.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit of %q: %v", ns, err)
	}

	if want := 1 + len(d.Rules); len(listing.Entries) != want {
		t.Fatalf("entries of %q = %d, want %d (the collection and each rule)", ns, len(listing.Entries), want)
	}

	for i := range listing.Entries {
		if listing.Entries[i].Reason != defaultReason {
			t.Fatalf("entry %d reason = %q, want %q", i, listing.Entries[i].Reason, defaultReason)
		}
	}

	check, err := log.Check(t.Context(), ns)
	if err != nil || !check.Valid {
		t.Fatalf("check of %q = %+v, %v, want a valid chain", ns, check, err)
	}
}

func testNamespaceDefaultRollback(t *testing.T, s access.Store) {
	t.Helper()

	ns := newNamespace("acme")
	d := newNamespaceDefault(ns.Name)
	// The second rule repeats the ID of the first: its insert fails after the
	// collection and the first rule are written.
	d.Rules[1].ID = d.Rules[0].ID

	if err := s.CreateNamespaceWithGrants(t.Context(), ns, nil, d, d.Entry); err == nil {
		t.Fatal("create namespace with a duplicate rule ID = nil, want an error")
	}

	wantNoNamespaceDefault(t, s, ns.Name)
}

// wantDefaultRefused checks that a store refuses d, and leaves nothing. When
// wantErr is not nil, the error wraps it.
func wantDefaultRefused(t *testing.T, s access.Store, d *access.NamespaceDefault, wantErr error) {
	t.Helper()

	ns := newNamespace("acme")

	err := s.CreateNamespaceWithGrants(t.Context(), ns, nil, d, d.Entry)
	if err == nil {
		t.Fatal("create namespace with a hostile default = nil, want an error")
	}

	if wantErr != nil && !errors.Is(err, wantErr) {
		t.Fatalf("create namespace with a hostile default = %v, want %v", err, wantErr)
	}

	wantNoNamespaceDefault(t, s, ns.Name)
}

func testNamespaceDefaultBadID(t *testing.T, s access.Store) {
	t.Helper()

	d := newNamespaceDefault("acme")
	d.Collection.ID = "../x"

	for i := range d.Rules {
		d.Rules[i].CollectionID = "../x"
	}

	wantDefaultRefused(t, s, d, nil)
}

func testNamespaceDefaultBadRule(t *testing.T, s access.Store) {
	t.Helper()

	d := newNamespaceDefault("acme")
	d.Rules[1].Tool = "bogus"

	wantDefaultRefused(t, s, d, nil)
}

func testNamespaceDefaultBadEntry(t *testing.T, s access.Store) {
	t.Helper()

	d := newNamespaceDefault("acme")
	d.Entry.Namespace = "acme"

	ns := newNamespace("acme")

	err := s.CreateNamespaceWithGrants(t.Context(), ns, nil, d, d.Entry)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("create namespace with an entry of another scope = %v, want audit.ErrInvalidEntry", err)
	}

	wantNoNamespaceDefault(t, s, ns.Name)
}

func testNamespaceDefaultCollectionOwner(t *testing.T, s access.Store) {
	t.Helper()

	d := newNamespaceDefault("acme")
	d.Collection.Ref.Namespace = "beta"

	wantDefaultRefused(t, s, d, access.ErrInvalid)
}

func testNamespaceDefaultRuleOwner(t *testing.T, s access.Store) {
	t.Helper()

	d := newNamespaceDefault("acme")
	d.Rules[1].Namespace = "beta"

	wantDefaultRefused(t, s, d, access.ErrInvalid)
}

func testNamespaceDefaultRuleCollection(t *testing.T, s access.Store) {
	t.Helper()

	d := newNamespaceDefault("acme")
	d.Rules[1].CollectionID = "col-fedcba9876543210"

	wantDefaultRefused(t, s, d, access.ErrInvalid)
}
