package workspace_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// unitSwitchAction is the action of a write of the switches of a unit.
const unitSwitchAction = "unit:set-overrides"

// switchEntry returns the entry template of a change of the switches of the
// unit of the fixture.
func switchEntry() audit.Entry {
	e := forceEntry()
	e.Subject = "alice"
	e.Action = unitSwitchAction

	return e
}

// TestSetOverridesRecordsTheChange proves that a change of the unit switches
// gives the store one entry with the time of the change and the old and the new
// values, and that a request that changes no switch saves nothing.
func TestSetOverridesRecordsTheChange(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	given := switchEntry()
	given.At = time.Time{}
	given.ObjectID = ""
	// The spare capacity lets an append write into the array of the caller.
	given.Changes = append(make([]audit.Change, 0, 4),
		audit.Change{Key: "session-id", Old: nil, New: "ses-1", Layer: "", TakesEffect: ""})

	first, err := f.svc.SetOverrides(ctx, f.ws.ID, forcedOnly(), given)
	if err != nil {
		t.Fatalf("turn on the forced-write switch: %v", err)
	}

	again, err := f.svc.SetOverrides(ctx, f.ws.ID, forcedOnly(), given)
	if err != nil {
		t.Fatalf("repeat the change: %v", err)
	}

	if again.Revision != first.Revision || again.Overrides != forcedOnly() {
		t.Fatalf(
			"repeat = revision %d, %+v; want revision %d unchanged",
			again.Revision,
			again.Overrides,
			first.Revision,
		)
	}

	if spare := given.Changes[:2][1]; spare.Key != "" {
		t.Errorf("the array of the caller holds %+v, want no change", spare)
	}

	entries := f.store.entriesWhere(func(audit.Entry) bool { return true })
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want one", entries)
	}

	e := entries[0]
	if !e.At.Equal(*f.now) || e.Action != unitSwitchAction {
		t.Fatalf("entry = %+v, want the action and the time %s", e, *f.now)
	}

	if e.ObjectID != f.ws.ID.String() {
		t.Fatalf("object ID = %q, want the ID %s of the unit", e.ObjectID, f.ws.ID)
	}

	checkUnitSwitchChanges(t, e.Changes)

	if len(given.Changes) != 1 {
		t.Fatalf("the service changed the entry of the caller: %+v", given.Changes)
	}
}

// checkUnitSwitchChanges checks that changes holds the change that the caller
// gave, and then both switches with the values before and after the write.
func checkUnitSwitchChanges(t *testing.T, changes []audit.Change) {
	t.Helper()

	want := audit.OverrideChanges(namespace.Overrides{Forced: false, Unlocked: false}, forcedOnly())
	if len(changes) != 3 || changes[0].Key != "session-id" {
		t.Fatalf("changes = %+v, want the change of the caller and both switches", changes)
	}

	for i, c := range changes[1:] {
		if c.Key != want[i].Key || c.Old == nil || *c.Old != *want[i].Old || c.New != want[i].New {
			t.Fatalf("change %d = %+v, want %+v", i, c, want[i])
		}
	}
}
