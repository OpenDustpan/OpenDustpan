package notify_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
)

const (
	unitID     = "ws-network1"
	remadeID   = "ws-network2"
	stackID    = "stk-web1"
	coreID     = "col-core1"
	otherColID = "col-edge1"
)

// unitNote returns a notification of the unit unitID.
func unitNote() notify.Notification {
	n := sample()
	n.ObjectID = unitID

	return n
}

func mustEntry(t *testing.T, kind notify.EntryKind, id string) notify.ObjectEntry {
	t.Helper()

	e, err := notify.NewObjectEntry(kind, id)
	if err != nil {
		t.Fatalf("NewObjectEntry(%s, %q): %v", kind, id, err)
	}

	return e
}

// TestNewObjectEntryRefusesNames is the hostile table of the boundary of the
// domain: an entry is a stable ID, never a name, a reference or a pattern.
func TestNewObjectEntryRefusesNames(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		kind notify.EntryKind
		id   string
	}{
		{"a unit name", notify.EntryUnit, "network"},
		{"a unit reference", notify.EntryUnit, "opentofu:shop/network"},
		{"a pattern", notify.EntryUnit, "opentofu:shop/*"},
		{"a Pulumi project prefix", notify.EntryUnit, "pulumi:shop/web/*"},
		{"a collection name", notify.EntryCollection, "core"},
		{"a collection reference", notify.EntryCollection, "shop/core"},
		{"a collection ID as a unit", notify.EntryUnit, coreID},
		{"a unit ID as a collection", notify.EntryCollection, unitID},
		{"a prefix alone", notify.EntryUnit, "ws-"},
		{"an empty unit ID", notify.EntryUnit, ""},
		{"a line break", notify.EntryUnit, "ws-a\nb"},
		{"a quote", notify.EntryCollection, "col-a'b"},
		{"an ID over the bound", notify.EntryUnit, "ws-" + strings.Repeat("a", notify.MaxEntryIDLen)},
		{"a settings entry with an ID", notify.EntrySettings, unitID},
		{"an unknown kind", notify.EntryKind("tool"), "opentofu"},
		{"an empty kind", notify.EntryKind(""), unitID},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := notify.NewObjectEntry(tc.kind, tc.id); !errors.Is(err, notify.ErrInvalid) {
				t.Fatalf("NewObjectEntry(%s, %q) err = %v, want ErrInvalid", tc.kind, tc.id, err)
			}
		})
	}

	for _, ok := range []struct {
		kind notify.EntryKind
		id   string
	}{
		{notify.EntryUnit, unitID},
		{notify.EntryUnit, stackID},
		{notify.EntryCollection, coreID},
		{notify.EntrySettings, ""},
	} {
		if _, err := notify.NewObjectEntry(ok.kind, ok.id); err != nil {
			t.Errorf("NewObjectEntry(%s, %q) = %v, want nil", ok.kind, ok.id, err)
		}
	}
}

// TestFilterValidateRefusesEntries covers the check of Filter.Validate. The
// zero entry is the removal test of the defense-in-depth check of each entry
// in validateObjects: remove it and the zero entry passes.
func TestFilterValidateRefusesEntries(t *testing.T) {
	t.Parallel()

	unit := mustEntry(t, notify.EntryUnit, unitID)
	cases := []struct {
		name string
		f    notify.Filter
	}{
		{"the zero entry", notify.Filter{Types: nil, Objects: []notify.ObjectEntry{{}}, Tools: nil, MinSeverity: 0}},
		{"one entry twice", notify.Filter{
			Types: nil, Objects: []notify.ObjectEntry{unit, unit}, Tools: nil, MinSeverity: 0,
		}},
		{"an unknown tool", notify.Filter{Types: nil, Objects: nil, Tools: []string{"terraform"}, MinSeverity: 0}},
		{"a tool label", notify.Filter{Types: nil, Objects: nil, Tools: []string{"OpenTofu"}, MinSeverity: 0}},
		{"one tool twice", notify.Filter{
			Types: nil, Objects: nil, Tools: []string{notify.ToolPulumi, notify.ToolPulumi}, MinSeverity: 0,
		}},
		{"too many tools", notify.Filter{
			Types: nil, Objects: nil, Tools: make([]string, notify.MaxFilterEntries+1), MinSeverity: 0,
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := tc.f.Validate(); !errors.Is(err, notify.ErrInvalid) {
				t.Fatalf("Validate = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestFilterMatchByStableID is the hostile table of the match: no name, no
// reference and no unit of another ID decides it.
func TestFilterMatchByStableID(t *testing.T) {
	t.Parallel()

	unit := mustEntry(t, notify.EntryUnit, unitID)
	core := mustEntry(t, notify.EntryCollection, coreID)
	settings := mustEntry(t, notify.EntrySettings, "")
	live := notify.FilterUnit{
		ID: unitID, Tool: notify.ToolOpenTofu, Reference: "opentofu:shop/network",
		CollectionID: coreID,
	}
	remade := notify.FilterUnit{
		ID: remadeID, Tool: notify.ToolOpenTofu, Reference: "opentofu:shop/network",
		CollectionID: coreID,
	}

	byObjects := func(es ...notify.ObjectEntry) notify.Filter {
		return notify.Filter{Types: nil, Objects: es, Tools: nil, MinSeverity: 0}
	}
	byTools := func(tools ...string) notify.Filter {
		return notify.Filter{Types: nil, Objects: nil, Tools: tools, MinSeverity: 0}
	}
	remadeNote := unitNote()
	remadeNote.ObjectID = remadeID
	noID := unitNote()
	noID.ObjectID = ""
	settingsNote := sample()
	settingsNote.Object = notify.NotificationsObject(settingsNote.Scope)

	cases := []struct {
		name string
		f    notify.Filter
		n    notify.Notification
		u    notify.FilterUnit
		want bool
	}{
		{"the unit entry", byObjects(unit), unitNote(), live, true},
		{
			"a renamed unit keeps the match", byObjects(unit), unitNote(),
			notify.FilterUnit{
				ID: unitID, Tool: notify.ToolOpenTofu, Reference: "opentofu:shop/core-network",
				CollectionID: "",
			},
			true,
		},
		{"a unit made again with the name", byObjects(unit), remadeNote, remade, false},
		{"a deleted unit", byObjects(unit), unitNote(), noUnit(), false},
		{"an empty object ID", byObjects(unit), noID, live, false},
		{"a unit of another ID", byObjects(unit), unitNote(), remade, false},
		{"a missing entry", byObjects(unit.AsMissing()), unitNote(), live, false},
		{"the collection entry", byObjects(core), unitNote(), live, true},
		{"another collection", byObjects(mustEntry(t, notify.EntryCollection, otherColID)), unitNote(), live, false},
		{
			"a unit in no collection", byObjects(core), unitNote(),
			notify.FilterUnit{ID: unitID, Tool: notify.ToolOpenTofu, Reference: "", CollectionID: ""},
			false,
		},
		{"the tool", byTools(notify.ToolOpenTofu), unitNote(), live, true},
		{"another tool", byTools(notify.ToolPulumi), unitNote(), live, false},
		{"a tool with no unit", byTools(notify.ToolOpenTofu), unitNote(), noUnit(), false},
		{"the settings entry", byObjects(settings), settingsNote, noUnit(), true},
		{"the settings entry and a unit notice", byObjects(settings), unitNote(), live, false},
		{"a unit entry and a settings notice", byObjects(unit), settingsNote, noUnit(), false},
		{"no object and no tool", byObjects(), unitNote(), noUnit(), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.f.Match(tc.n, tc.u); got != tc.want {
				t.Fatalf("Match = %t, want %t", got, tc.want)
			}
		})
	}
}

// unitPorts is the ports of notify.Route: the reader allows alice, and the
// units come from a map. It counts the reads of a unit.
type unitPorts struct {
	reader

	units map[string]notify.FilterUnit
	err   error
	reads *int
}

func (o unitPorts) FilterUnit(_ context.Context, _ notify.Scope, id string) (notify.FilterUnit, error) {
	*o.reads++

	if o.err != nil {
		return noUnit(), o.err
	}

	u, ok := o.units[id]
	if !ok {
		return noUnit(), notify.ErrNotFound
	}

	return u, nil
}

func noUnit() notify.FilterUnit {
	return notify.FilterUnit{ID: "", Tool: "", Reference: "", CollectionID: ""}
}

var errStore = errors.New("store failed")

// TestRouteReadsTheUnitByID covers the read of the unit in Route: one read for
// all subscriptions, a fail-closed answer with no ports or a failed read, and
// no read for a server notice or an object ID that is not a unit ID.
func TestRouteReadsTheUnitByID(t *testing.T) {
	t.Parallel()

	unit := mustEntry(t, notify.EntryUnit, unitID)
	sub := func(id string) notify.Subscription {
		return notify.Subscription{
			ID: id, Scope: sample().Scope, Sink: "snk-1", State: notify.SubscriptionStateActive, Reason: "",
			CreatedBy: "alice", Version: 1,
			Filter: notify.Filter{Types: nil, Objects: []notify.ObjectEntry{unit}, Tools: nil, MinSeverity: 0},
		}
	}
	subs := []notify.Subscription{sub("sub-1"), sub("sub-2")}
	live := notify.FilterUnit{ID: unitID, Tool: notify.ToolOpenTofu, Reference: "", CollectionID: ""}
	alice := reader{"alice": true}

	reads := 0
	ports := unitPorts{reader: alice, units: map[string]notify.FilterUnit{unitID: live}, err: nil, reads: &reads}

	got, err := notify.Route(t.Context(), unitNote(), subs, ports, discardDenial)
	if err != nil || len(got) != 2 || reads != 1 {
		t.Fatalf("Route = %d subscriptions, %v, %d reads; want 2, nil, 1 read", len(got), err, reads)
	}

	_, err = notify.Route(t.Context(), unitNote(), subs, nil, discardDenial)
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("Route with no ports = %v, want ErrInvalid", err)
	}

	// Removal test of the nil check of Route: a filter that reads no unit
	// never reaches the inner check of the unit read.
	typesOnly := sub("sub-3")
	typesOnly.Filter = notify.Filter{Types: []string{"job.*"}, Objects: nil, Tools: nil, MinSeverity: 0}

	_, err = notify.Route(t.Context(), unitNote(), []notify.Subscription{typesOnly}, nil, discardDenial)
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("Route of a type filter with no ports = %v, want ErrInvalid", err)
	}

	failing := unitPorts{reader: alice, units: nil, err: errStore, reads: &reads}

	_, err = notify.Route(t.Context(), unitNote(), subs, failing, discardDenial)
	if !errors.Is(err, errStore) {
		t.Fatalf("Route with a failed read = %v, want the error of the store", err)
	}

	// A server notice and an object ID that is not a unit ID read nothing.
	reads = 0
	server := unitNote()
	server.Scope = notify.ServerScope()
	notUnit := unitNote()
	notUnit.ObjectID = "sub-1"

	for _, n := range []notify.Notification{server, notUnit} {
		_, err = notify.Route(t.Context(), n, subs, failing, discardDenial)
		if err != nil || reads != 0 {
			t.Fatalf("Route(%s) = %v with %d reads, want nil and no read", n.ObjectID, err, reads)
		}
	}
}
