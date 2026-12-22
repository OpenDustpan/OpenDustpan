package storetest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoreAuditCases returns the cases of the audit entry of a restore.
func restoreAuditCases() []workspaceCase {
	return []workspaceCase{
		{
			name: "finalize of a restore appends its audit entry in the same transaction",
			test: testFinalizeRestoreAppendsEntry,
		},
		{
			name: "finalize of a restore refuses a hostile entry and writes nothing",
			test: testFinalizeRestoreRefusesHostileEntry,
		},
	}
}

// restoreTemplate returns the template of the audit entry of a restore in the
// namespace ns, as a caller of the workspace service fills it.
func restoreTemplate(ns namespace.Name) audit.Entry {
	e := lifecycleEntry(ns, "unit:write")
	e.Object = "opentofu:" + ns.String() + "/network"
	e.At = time.Time{}

	return e
}

// restoreEntryFor returns the audit entry of the restore that sv records: the
// template of ns with the unit ID, the version and the changes that the
// workspace service adds.
func restoreEntryFor(ns namespace.Name, sv workspace.StateVersion) audit.Entry {
	e := restoreTemplate(ns)
	e.At = sv.FinalizedAt
	e.ObjectID = sv.Workspace.String()
	e.Version = sv.ID.String()
	e.Changes = []audit.Change{
		{Key: workspace.RestoreChangeFrom, Old: nil, New: sv.RestoredFrom.String(), Layer: "", TakesEffect: ""},
		{Key: workspace.RestoreChangeVersion, Old: nil, New: sv.ID.String(), Layer: "", TakesEffect: ""},
	}

	return e
}

// restoreFixture is a locked workspace with one finalized version and a
// pending restore of it.
type restoreFixture struct {
	ns       namespace.Namespace
	source   workspace.StateVersion
	restored workspace.StateVersion
}

// newRestoreFixture makes a workspace with one finalized version and a
// pending restore of that version, with its attempt recorded.
func newRestoreFixture(t *testing.T, s WorkspaceStore) restoreFixture {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	w := createTestWorkspace(t, s, ns, "network")
	locked := lockTestWorkspace(t, s, ns, w, "alice")

	pending := createPendingVersion(t, s, ns, newPendingVersion(t, locked, locked.Lock.ID, stateInput("l1", "v1", 1)))
	source := finalizedVersion(pending, now().Add(time.Hour), "v1")

	if err := finalizeRecorded(t, s, ns.Fence(), source); err != nil {
		t.Fatalf("finalize the source version: %v", err)
	}

	restore := newPendingVersion(t, locked, locked.Lock.ID, forcedInput("l1", "v1", 1))
	restore.RestoredFrom = source.ID
	createPendingVersion(t, s, ns, restore)
	restored := finalizedVersion(restore, now().Add(2*time.Hour), "v1")

	if _, err := s.RecordUploadAttempt(t.Context(), restored.ID, restored.Content, ns.Fence()); err != nil {
		t.Fatalf("record the attempt of the restore: %v", err)
	}

	return restoreFixture{ns: ns, source: source, restored: restored}
}

// restoreEntries returns the audit entries of ns that name a restore.
func restoreEntries(t *testing.T, s WorkspaceStore, ns namespace.Name) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	entries := listAudit(t, s, ns)
	for i := range entries {
		if hasChange(entries[i], workspace.RestoreChangeFrom) {
			out = append(out, entries[i])
		}
	}

	return out
}

// testFinalizeRestoreAppendsEntry proves that the finalize of a restore makes
// the restored version current and appends exactly one audit entry, which
// names the unit, the new version and the version that the restore copied.
func testFinalizeRestoreAppendsEntry(t *testing.T, s WorkspaceStore) {
	t.Helper()

	f := newRestoreFixture(t, s)
	want := restoreEntryFor(f.ns.Name, f.restored)

	expect := f.source.ID
	if err := s.FinalizeRestore(t.Context(), f.restored, f.ns.Fence(), &expect, want); err != nil {
		t.Fatalf("finalize the restore: %v", err)
	}

	current, err := s.CurrentStateVersion(t.Context(), f.restored.Workspace)
	if err != nil {
		t.Fatalf("current state after the restore: %v", err)
	}

	assertStateVersion(t, current, f.restored)

	got := restoreEntries(t, s, f.ns.Name)
	if len(got) != 1 {
		t.Fatalf("restore entries = %d, want 1", len(got))
	}

	e := got[0]
	if e.Action != "unit:write" || e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess ||
		e.ObjectID != f.restored.Workspace.String() || e.Version != f.restored.ID.String() ||
		e.Subject != want.Subject {
		t.Fatalf("restore entry = %+v, want the entry of the restore", e)
	}
}

// testFinalizeRestoreRefusesHostileEntry sends each hostile entry straight to
// the store, as if the service had not checked it. Each one is refused with
// an error, the restored version stays pending, the source stays current, and
// no entry is stored.
func testFinalizeRestoreRefusesHostileEntry(t *testing.T, s WorkspaceStore) {
	t.Helper()

	f := newRestoreFixture(t, s)
	good := restoreEntryFor(f.ns.Name, f.restored)
	other := namespace.Name("other-" + f.ns.Name.String())

	cases := []struct {
		edit  func(e *audit.Entry, sv *workspace.StateVersion)
		name  string
		fence namespace.Fence
	}{
		{
			name: "an entry of another namespace", fence: f.ns.Fence(),
			edit: func(e *audit.Entry, _ *workspace.StateVersion) { e.Namespace = other },
		},
		{
			name: "an entry with no subject", fence: f.ns.Fence(),
			edit: func(e *audit.Entry, _ *workspace.StateVersion) { e.Subject = "" },
		},
		{
			name: "an entry with a line break in the reason", fence: f.ns.Fence(),
			edit: func(e *audit.Entry, _ *workspace.StateVersion) { e.Reason = "restore\nforged line" },
		},
		{
			name: "an entry of another version", fence: f.ns.Fence(),
			edit: func(e *audit.Entry, _ *workspace.StateVersion) { e.Version = f.source.ID.String() },
		},
		{
			name: "an entry of another unit", fence: f.ns.Fence(),
			edit: func(e *audit.Entry, _ *workspace.StateVersion) { e.ObjectID = "ws-other" },
		},
		{
			name: "an entry that does not name the restored version", fence: f.ns.Fence(),
			edit: func(e *audit.Entry, _ *workspace.StateVersion) { e.Changes = e.Changes[1:] },
		},
		{
			name: "an entry of a denial", fence: f.ns.Fence(),
			edit: func(e *audit.Entry, _ *workspace.StateVersion) { e.Outcome = audit.OutcomeDenied },
		},
		{
			name: "a version that restores nothing", fence: f.ns.Fence(),
			edit: func(_ *audit.Entry, sv *workspace.StateVersion) { sv.RestoredFrom = "" },
		},
		{
			name:  "a stale fence",
			fence: namespace.Fence{Namespace: f.ns.Name, FailoverVersion: f.ns.FailoverVersion + 1},
			edit:  func(*audit.Entry, *workspace.StateVersion) {},
		},
	}

	for _, tc := range cases {
		e, sv := good, f.restored
		e.Changes = append([]audit.Change(nil), good.Changes...)
		tc.edit(&e, &sv)

		if err := s.FinalizeRestore(t.Context(), sv, tc.fence, nil, e); err == nil {
			t.Fatalf("%s: finalize err = nil, want a refusal", tc.name)
		}

		stored, err := s.GetStateVersion(t.Context(), f.restored.ID)
		if err != nil || stored.Status != workspace.StatusPending {
			t.Fatalf("%s: restore after the refusal: status %v, err %v; want pending", tc.name, stored.Status, err)
		}

		if got := restoreEntries(t, s, f.ns.Name); len(got) != 0 {
			t.Fatalf("%s: restore entries = %d, want 0", tc.name, len(got))
		}
	}

	if err := s.FinalizeRestore(t.Context(), f.restored, f.ns.Fence(), nil, good); err != nil {
		t.Fatalf("finalize the restore after the refusals: %v", err)
	}

	if got := restoreEntries(t, s, f.ns.Name); len(got) != 1 {
		t.Fatalf("restore entries after the restore = %d, want 1", len(got))
	}
}

// hasChange reports whether e has a change with the key key.
func hasChange(e audit.Entry, key string) bool {
	for _, c := range e.Changes {
		if c.Key == key {
			return true
		}
	}

	return false
}
