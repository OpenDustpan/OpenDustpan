package storetest

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// overrideAuditCases returns the cases of the audit entry of a change of the
// override switches of a namespace and of a unit.
func overrideAuditCases() []workspaceCase {
	return []workspaceCase{
		{
			name: "a namespace switch change appends its entry with the old and new values",
			test: testNamespaceSwitchEntry,
		},
		{name: "a namespace switch write that changes nothing appends no entry", test: testNamespaceSwitchNoChange},
		{name: "a namespace switch write with a refused entry changes nothing", test: testNamespaceSwitchRefusedEntry},
		{
			name: "a namespace switch write under the fence of another namespace changes nothing",
			test: testNamespaceSwitchOtherFence,
		},
		{
			name: "namespace switch writes at the same time append an unbroken chain of values",
			test: testNamespaceSwitchAtOnce,
		},
		{
			name: "a namespace switch write whose audit append fails changes nothing",
			test: testNamespaceSwitchFailedAppend,
		},
		{name: "a unit switch change appends its entry in its transaction", test: testUnitSwitchEntry},
		{name: "a unit switch write whose audit append fails changes nothing", test: testUnitSwitchFailedAppend},
	}
}

// switchAction is the action of a write of the switches of a namespace.
const switchAction = "namespace:set-overrides"

// switchEntry returns the audit entry that the suite passes to a write of the
// override switches of the namespace ns.
func switchEntry(ns namespace.Name) audit.Entry {
	e := releaseEntry(ns)
	e.Action = switchAction
	e.Object = ns.String()
	e.Reason = ""

	return e
}

// setOverrides writes the override switches of the namespace called name with
// an entry in the namespace of fence. Each built-in store records them, so a
// store that cannot fails the test: a skip would hide a write with no entry.
func setOverrides(
	t *testing.T, s any, name namespace.Name, ov namespace.Overrides, fence namespace.Fence,
) error {
	t.Helper()

	return recorderOf(t, s).SetOverridesRecording(t.Context(), name, ov, fence, switchEntry(fence.Namespace))
}

// switchRecorder is a store of any type as the recorder of the changes of a
// namespace.
type switchRecorder struct {
	audit.NamespaceRecorder
}

// recorderOf returns s as the recorder of the changes of a namespace.
func recorderOf(t *testing.T, s any) switchRecorder {
	t.Helper()

	recorder, ok := s.(audit.NamespaceRecorder)
	if !ok {
		t.Fatalf("store %T does not record the changes of a namespace", s)
	}

	return switchRecorder{NamespaceRecorder: recorder}
}

// checkSwitchChanges checks that e holds first the change that the caller gave
// and then both switches with the values before and after the write.
func checkSwitchChanges(t *testing.T, e audit.Entry, given int, from, to namespace.Overrides) {
	t.Helper()

	want := audit.OverrideChanges(from, to)
	if len(e.Changes) != given+len(want) {
		t.Fatalf("changes = %+v, want %d of the caller and the two switches", e.Changes, given)
	}

	got := make(map[string]audit.Change, len(e.Changes))
	for _, c := range e.Changes {
		got[c.Key] = c
	}

	for _, w := range want {
		c, ok := got[w.Key]
		if !ok || c.Old == nil || *c.Old != *w.Old || c.New != w.New {
			t.Fatalf("change %s = %+v, want %s to %s", w.Key, c, *w.Old, w.New)
		}
	}
}

// checkNamespaceSwitches checks the stored switches of the namespace ns and
// the number of its audit entries.
func checkNamespaceSwitches(
	t *testing.T, s WorkspaceStore, ns namespace.Name, want namespace.Overrides, entries int,
) {
	t.Helper()

	got, err := s.GetNamespace(t.Context(), ns)
	if err != nil || got.Overrides != want {
		t.Fatalf("namespace switches = %+v, %v; want %+v", got.Overrides, err, want)
	}

	if list := listReleaseEntries(t, s, ns); len(list) != entries {
		t.Fatalf("audit entries = %+v, want %d", list, entries)
	}
}

// testNamespaceSwitchEntry changes the switches two times. Each change appends
// one entry with the values that it replaced, and keeps the caller's change.
func testNamespaceSwitchEntry(t *testing.T, s WorkspaceStore) {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	off := namespace.Overrides{Forced: false, Unlocked: false}
	forced := namespace.Overrides{Forced: true, Unlocked: false}
	unlocked := namespace.Overrides{Forced: false, Unlocked: true}

	given := switchEntry(ns.Name)
	// The spare capacity shows a store that appends into the array of the caller.
	spare := make([]audit.Change, 1, 4)
	spare[0] = audit.Change{Key: "session-id", Old: nil, New: "ses-1", Layer: "", TakesEffect: ""}
	given.Changes = spare

	for _, ov := range []namespace.Overrides{forced, unlocked} {
		if err := recorderOf(t, s).SetOverridesRecording(t.Context(), ns.Name, ov, ns.Fence(), given); err != nil {
			t.Fatalf("set switches %+v: %v", ov, err)
		}
	}

	if after := spare[:cap(spare)][1]; after.Key != "" {
		t.Fatalf("the store wrote %+v into the array of the caller", after)
	}

	checkNamespaceSwitches(t, s, ns.Name, unlocked, 2)

	// The list gives the newest entry first.
	list := listReleaseEntries(t, s, ns.Name)
	checkSwitchChanges(t, list[1], 1, off, forced)
	checkSwitchChanges(t, list[0], 1, forced, unlocked)

	if e := list[0]; e.Subject != given.Subject || e.Action != given.Action || e.Object != given.Object {
		t.Fatalf("entry = %+v, want the subject, action and object of the caller", e)
	}
}

// testNamespaceSwitchNoChange writes the values that the namespace holds.
func testNamespaceSwitchNoChange(t *testing.T, s WorkspaceStore) {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	off := namespace.Overrides{Forced: false, Unlocked: false}

	if err := setOverrides(t, s, ns.Name, off, ns.Fence()); err != nil {
		t.Fatalf("set the same switches: %v", err)
	}

	checkNamespaceSwitches(t, s, ns.Name, off, 0)
}

// testNamespaceSwitchRefusedEntry gives an entry of another namespace and an
// entry that is not valid.
func testNamespaceSwitchRefusedEntry(t *testing.T, s WorkspaceStore) {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	on := namespace.Overrides{Forced: true, Unlocked: true}

	invalid := switchEntry(ns.Name)
	invalid.Reason = "first\nsecond"

	refused := []audit.Entry{switchEntry("other"), invalid}

	for i := range refused {
		e := refused[i]

		err := recorderOf(t, s).SetOverridesRecording(t.Context(), ns.Name, on, ns.Fence(), e)
		if !errors.Is(err, audit.ErrInvalidEntry) {
			t.Fatalf("set switches with entry %+v: err = %v, want ErrInvalidEntry", e, err)
		}
	}

	checkNamespaceSwitches(t, s, ns.Name, namespace.Overrides{Forced: false, Unlocked: false}, 0)
}

// checkSwitchChain checks that the entries of the namespace ns start with both
// switches off, that each one starts with the values that the entry before it
// left, and that the last one left the stored values.
func checkSwitchChain(t *testing.T, s WorkspaceStore, ns namespace.Name) {
	t.Helper()

	values := map[string]string{audit.ChangeAllowForcedWrites: "false", audit.ChangeAllowUnlockedWrites: "false"}

	// The list gives the newest entry first.
	list := listReleaseEntries(t, s, ns)
	slices.Reverse(list)

	for i := range list {
		for _, c := range list[i].Changes {
			if c.Old == nil || *c.Old != values[c.Key] {
				t.Fatalf("entry %d has the change %+v, want the old value %s", list[i].Sequence, c, values[c.Key])
			}

			values[c.Key] = c.New
		}
	}

	got, err := s.GetNamespace(t.Context(), ns)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	for _, c := range audit.OverrideChanges(got.Overrides, got.Overrides) {
		if values[c.Key] != c.New {
			t.Fatalf("the last entry leaves %s = %s, and the store holds %s", c.Key, values[c.Key], c.New)
		}
	}
}

// testNamespaceSwitchAtOnce turns the switches on and off at the same time.
// Each write passes, and the old values of each entry are the new values of
// the entry before it.
func testNamespaceSwitchAtOnce(t *testing.T, s WorkspaceStore) {
	t.Helper()

	const writes = 16

	ns := newWorkspaceNamespace(t, s, "acme")
	errs := make([]error, writes)

	var wg sync.WaitGroup

	for i := range writes {
		wg.Go(func() {
			ov := namespace.Overrides{Forced: i%2 == 0, Unlocked: i%3 == 0}
			errs[i] = setOverrides(t, s, ns.Name, ov, ns.Fence())
		})
	}

	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatalf("set the switches at the same time: %v", err)
	}

	checkSwitchChain(t, s, ns.Name)
}

// testNamespaceSwitchOtherFence writes the switches of one namespace with the
// valid fence and the valid entry of another.
func testNamespaceSwitchOtherFence(t *testing.T, s WorkspaceStore) {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	other := newWorkspaceNamespace(t, s, "globex")
	on := namespace.Overrides{Forced: true, Unlocked: true}
	off := namespace.Overrides{Forced: false, Unlocked: false}

	if err := setOverrides(t, s, ns.Name, on, other.Fence()); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("set switches under the fence of another namespace: err = %v, want ErrFenced", err)
	}

	checkNamespaceSwitches(t, s, ns.Name, off, 0)
	checkNamespaceSwitches(t, s, other.Name, off, 0)
}

// breakAppends makes the audit appends of s fail, or skips the test.
func breakAppends(t *testing.T, s WorkspaceStore) {
	t.Helper()

	breaker, ok := s.(AuditBreaker)
	if !ok {
		t.Skip("store cannot make an audit append fail")
	}

	if err := breaker.BreakAuditAppends(t.Context()); err != nil {
		t.Fatalf("break audit appends: %v", err)
	}
}

// testNamespaceSwitchFailedAppend expects that a failed append keeps the
// switches as they were (fail closed).
func testNamespaceSwitchFailedAppend(t *testing.T, s WorkspaceStore) {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")

	breakAppends(t, s)

	if err := setOverrides(t, s, ns.Name, namespace.Overrides{Forced: true, Unlocked: true}, ns.Fence()); err == nil {
		t.Fatal("set switches with a failing audit append: err = nil, want an error")
	}

	got, err := s.GetNamespace(t.Context(), ns.Name)
	if err != nil || got.Overrides != (namespace.Overrides{Forced: false, Unlocked: false}) {
		t.Fatalf("namespace switches = %+v, %v; want both off", got.Overrides, err)
	}
}

// switchedUnit returns w with both switches on, as the next revision.
func switchedUnit(w workspace.Workspace) workspace.Workspace {
	w.Overrides = namespace.Overrides{Forced: true, Unlocked: true}
	w.Revision++

	return w
}

// testUnitSwitchEntry saves the switches of a unit with their entry.
func testUnitSwitchEntry(t *testing.T, s WorkspaceStore) {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	w := createTestWorkspace(t, s, ns, "network")
	on := switchedUnit(w)

	entry := releaseEntry(ns.Name)
	entry.Changes = audit.OverrideChanges(w.Overrides, on.Overrides)

	if err := s.SaveWorkspaceRecording(t.Context(), on, ns.Fence(), entry); err != nil {
		t.Fatalf("save the unit switches: %v", err)
	}

	got, err := s.GetWorkspaceByID(t.Context(), w.ID)
	if err != nil || got.Overrides != on.Overrides {
		t.Fatalf("unit switches = %+v, %v; want both on", got.Overrides, err)
	}

	checkReleaseEntry(t, s, ns.Name, w, "")
	checkSwitchChanges(t, listReleaseEntries(t, s, ns.Name)[0], 0, w.Overrides, on.Overrides)
}

// testUnitSwitchFailedAppend expects that a failed append keeps the switches
// of the unit as they were (fail closed).
func testUnitSwitchFailedAppend(t *testing.T, s WorkspaceStore) {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	w := createTestWorkspace(t, s, ns, "network")

	breakAppends(t, s)

	if err := s.SaveWorkspaceRecording(t.Context(), switchedUnit(w), ns.Fence(), releaseEntry(ns.Name)); err == nil {
		t.Fatal("save the unit switches with a failing audit append: err = nil, want an error")
	}

	got, err := s.GetWorkspaceByID(t.Context(), w.ID)
	if err != nil {
		t.Fatalf("get workspace: %v", err)
	}

	assertWorkspace(t, got, w)
}
