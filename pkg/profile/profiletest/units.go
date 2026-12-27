package profiletest

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Tools of the sources that the cases make.
const (
	pulumi   = "pulumi"
	opentofu = "opentofu"
)

// unitCases are the cases of Revision.Units.
func unitCases() []struct {
	name string
	test func(t *testing.T, s Store)
} {
	return []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"a revision keeps its sources", testUnitsKept},
		{"a revision keeps the byte order of its sources under any collation", testUnitsCollation},
		{"a revision with sources that are not valid is refused and changes nothing", testUnitsRefused},
		{"a purge of a source changes no revision", testUnitsOfPurgedSource},
		{"a stale fence writes no sources", testUnitsFenced},
		{"a purge of the profile removes its sources", testUnitsPurged},
	}
}

func unitRead(block, key string, unit identity.Object) profile.UnitRead {
	return profile.UnitRead{Block: block, Key: key, Unit: unit}
}

// createWithUnits creates the profile name whose first revision has units.
func createWithUnits(
	t *testing.T, s Store, ns namespace.Namespace, name string, units ...profile.UnitRead,
) profile.Profile {
	t.Helper()

	p, r := newProfile(ns.Name, name)
	r.Units = units

	got, err := s.Profiles.Create(t.Context(), p, r, ns.Fence(), entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Create(%q) with sources %v: %v", name, units, err)
	}

	return got
}

// wantUnits checks the sources of revision number of p.
func wantUnits(t *testing.T, s Store, p profile.Profile, number int, want ...profile.UnitRead) {
	t.Helper()

	r, err := s.Profiles.Revision(t.Context(), p.Namespace, p.ID, profile.At{Number: number, Tag: ""})
	if err != nil {
		t.Fatalf("Revision %d of %s: %v", number, p.Name, err)
	}

	if !slices.Equal(r.Units, want) {
		t.Errorf("Units of revision %d of %s = %+v, want %+v", number, p.Name, r.Units, want)
	}
}

func needUnits(t *testing.T, s Store) {
	t.Helper()

	if s.NewUnit == nil || s.DeleteUnit == nil || s.PurgeUnit == nil {
		t.Skip("the store makes no stack and no workspace")
	}
}

func testUnitsKept(t *testing.T, s Store) {
	t.Helper()
	needUnits(t, s)

	ns := newNamespace(t, s, "acme")
	network := s.NewUnit(t, "acme", opentofu, "network")
	app := s.NewUnit(t, "acme", pulumi, "app/dev")

	// The order is that of the bytes: an uppercase letter comes before "_",
	// and "_" comes before a lowercase letter.
	first := []profile.UnitRead{
		unitRead("Z", "core", app),
		unitRead("a", "B", network),
		unitRead("a", "_x", app),
		unitRead("a", "b", network),
	}
	second := []profile.UnitRead{unitRead("a", "b", app)}

	p := createWithUnits(t, s, ns, "reader", first...)

	r := nextRevision(p, doc)
	r.Units = second

	p, err := s.Profiles.Save(t.Context(), anchor(ns.Name, p.ID, p.Latest), r, ns.Fence(),
		entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	wantUnits(t, s, p, 1, first...)
	wantUnits(t, s, p, secondRevision, second...)

	p = save(t, s, ns, p, doc)
	wantUnits(t, s, p, p.Latest)

	revs, err := s.Profiles.Revisions(t.Context(), ns.Name, p.ID, 0, bigPage)
	if err != nil || len(revs) != p.Latest {
		t.Fatalf("Revisions = %d, %v, want %d", len(revs), err, p.Latest)
	}

	if !slices.Equal(revs[1].Units, second) || !slices.Equal(revs[2].Units, first) {
		t.Errorf(
			"Revisions hold the sources %+v and %+v, want %+v and %+v",
			revs[1].Units,
			revs[2].Units,
			second,
			first,
		)
	}
}

// testUnitsCollation gives the source columns a collation that sorts "a"
// before "Z". The sources keep the order of the bytes.
func testUnitsCollation(t *testing.T, s Store) {
	t.Helper()

	if s.Collation == nil {
		t.Skip("the store keeps one order of the text")
	}

	s.Collation(t)
	testUnitsKept(t, s)
}

func testUnitsRefused(t *testing.T, s Store) {
	t.Helper()
	needUnits(t, s)

	ns := newNamespace(t, s, "acme")
	newNamespace(t, s, "other")

	unit := s.NewUnit(t, "acme", opentofu, "network")
	foreign := s.NewUnit(t, "other", opentofu, "network")
	// The name is of this namespace, and the ID is of the other one.
	stolen := unit.WithUnitID(foreign.UnitID())
	// The other namespace can restore this one, with its ID.
	deleted := s.NewUnit(t, "other", opentofu, "deleted")
	s.DeleteUnit(t, deleted)

	deletedStack := s.NewUnit(t, "other", pulumi, "app/deleted")
	s.DeleteUnit(t, deletedStack)

	stack := s.NewUnit(t, "acme", pulumi, "app/dev")
	// The name is of the other namespace, and the ID is of this one.
	renamed := foreign.WithUnitID(unit.UnitID())
	host := create(t, s, ns, "host")

	for name, units := range map[string][]profile.UnitRead{
		"no block":                              {unitRead("", "core", unit)},
		"no key":                                {unitRead("net", "", unit)},
		"a key that is not valid":               {unitRead("net", "a.b", unit)},
		"no unit":                               {unitRead("net", "core", identity.Object{})},
		"a namespace":                           {unitRead("net", "core", identity.NamespaceObject(ns.Name))},
		"no ID":                                 {unitRead("net", "core", unit.WithUnitID(""))},
		"an ID that is not valid":               {unitRead("net", "core", unit.WithUnitID("a'b"))},
		"a unit of another namespace":           {unitRead("net", "core", foreign)},
		"the ID of a unit of another namespace": {unitRead("net", "core", stolen)},
		"the ID of a unit under another namespace":      {unitRead("net", "core", renamed)},
		"the ID of a deleted unit of another namespace": {unitRead("net", "core", unit.WithUnitID(deleted.UnitID()))},
		"the ID of a deleted stack of another namespace": {
			unitRead("net", "core", stack.WithUnitID(deletedStack.UnitID())),
		},
		"the ID of a stack under a workspace": {unitRead("net", "core", unit.WithUnitID(stack.UnitID()))},
		"the ID of a workspace under a stack": {unitRead("net", "core", stack.WithUnitID(unit.UnitID()))},
		"one ID under two tools": {
			unitRead("net", "a", stack.WithUnitID(unit.UnitID())), unitRead("net", "b", unit),
		},
		"the same key twice":                       {unitRead("net", "core", unit), unitRead("net", "core", unit)},
		"keys out of order":                        {unitRead("net", "b", unit), unitRead("net", "a", unit)},
		"blocks out of order":                      {unitRead("b", "core", unit), unitRead("a", "core", unit)},
		"a valid source before one that is stolen": {unitRead("net", "a", unit), unitRead("net", "b", stolen)},
	} {
		t.Run(name, func(t *testing.T) {
			p, r := newProfile(ns.Name, "new")
			r.Units = units

			_, err := s.Profiles.Create(t.Context(), p, r, ns.Fence(), entries(ns.Name, "profile:write"))
			wantErr(t, "Create", err, profile.ErrInvalid)

			if _, getErr := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(p.ID)); getErr == nil {
				t.Error("a refused Create stored the profile")
			}

			r = nextRevision(host, doc)
			r.Units = units

			_, err = s.Profiles.Save(t.Context(), anchor(ns.Name, host.ID, host.Latest), r, ns.Fence(),
				entries(ns.Name, "profile:write"))
			wantErr(t, "Save", err, profile.ErrInvalid)
		})
	}

	got, err := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(host.ID))
	if err != nil || got.Latest != 1 {
		t.Errorf("a refused Save moved the newest revision: %+v, %v", got, err)
	}
}

// testUnitsOfPurgedSource purges the source of a revision. The revision keeps
// its ID, also when a new unit has the name, and a rollback can copy it.
func testUnitsOfPurgedSource(t *testing.T, s Store) {
	t.Helper()
	needUnits(t, s)

	ns := newNamespace(t, s, "acme")
	old := unitRead("net", "core", s.NewUnit(t, "acme", opentofu, "network"))
	p := createWithUnits(t, s, ns, "reader", old)

	s.PurgeUnit(t, old.Unit)
	wantUnits(t, s, p, 1, old)

	if again := s.NewUnit(t, "acme", opentofu, "network"); again.UnitID() == old.Unit.UnitID() {
		t.Fatal("the new unit has the ID of the purged unit")
	}

	wantUnits(t, s, p, 1, old)

	r := nextRevision(p, doc)
	r.Units = []profile.UnitRead{old}

	p, err := s.Profiles.Save(t.Context(), anchor(ns.Name, p.ID, p.Latest), r, ns.Fence(),
		entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Save with a purged source: %v", err)
	}

	wantUnits(t, s, p, secondRevision, old)
}

func testUnitsFenced(t *testing.T, s Store) {
	t.Helper()
	needUnits(t, s)

	ns := newNamespace(t, s, "acme")
	unit := unitRead("net", "core", s.NewUnit(t, "acme", opentofu, "network"))
	p := create(t, s, ns, "reader")

	stale := ns.Fence()
	stale.FailoverVersion = ns.FailoverVersion - 1

	r := nextRevision(p, doc)
	r.Units = []profile.UnitRead{unit}

	_, err := s.Profiles.Save(t.Context(), anchor(ns.Name, p.ID, p.Latest), r, stale, entries(ns.Name, "profile:write"))
	wantErr(t, "Save", err, namespace.ErrFenced)
	wantUnits(t, s, p, 0)
}

// testUnitsPurged purges a profile with sources. The sources of another
// profile stay.
func testUnitsPurged(t *testing.T, s Store) {
	t.Helper()
	needUnits(t, s)

	ns := newNamespace(t, s, "acme")
	unit := unitRead("net", "core", s.NewUnit(t, "acme", opentofu, "network"))
	keep := createWithUnits(t, s, ns, "keep", unit)
	gone := createWithUnits(t, s, ns, "gone", unit)

	remove(t, s, ns, gone)

	if err := purge(s, ns, gone.ID, purgeAfter()); err != nil {
		t.Fatalf("Purge: %v", err)
	}

	if n := s.Remnants(t, ns.Name, gone.ID); n != 0 {
		t.Errorf("Remnants after the purge = %d, want 0", n)
	}

	wantUnits(t, s, keep, 1, unit)
}
