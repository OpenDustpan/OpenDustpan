package storetest

import (
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// stackRestoreEntryFor returns the audit entry of the restore u of the stack
// with the ID stackID in ns, as the update service builds it.
func stackRestoreEntryFor(ns namespace.Name, stackID stack.ID, u stack.Update) audit.Entry {
	e := lifecycleEntry(ns, "unit:write")
	e.At = u.EndedAt
	e.ObjectID = stackID.String()
	e.Version = strconv.FormatInt(u.Version, 10)
	e.Changes = []audit.Change{
		{
			Key: stack.RestoreChangeFrom, Old: nil, New: strconv.FormatInt(u.RestoredFrom, 10),
			Layer: "", TakesEffect: "",
		},
		{Key: stack.RestoreChangeVersion, Old: nil, New: e.Version, Layer: "", TakesEffect: ""},
	}

	return e
}

// stackRestoreFixture runs one succeeded update of the stack of f and starts a
// restore of its version. It returns the running restore and the stack ID.
func stackRestoreFixture(t *testing.T, f fixture) (stack.Update, stack.ID) {
	t.Helper()

	f.end(t, f.run(t, f.ref, "u1", mutating()), stack.StatusSucceeded)

	restore := f.run(t, f.ref, "r1", stack.Plan{
		Kind: stack.KindRestore, DryRun: false, CreatedBy: "alice@example.com", RestoredFrom: 1, GitHead: "",
		GateBasis: "",
	})

	st, err := f.s.GetStack(t.Context(), f.ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	return restore, st.ID
}

// stackRestoreEntries returns the audit entries of ns that name a restore.
func stackRestoreEntries(t *testing.T, s any, ns namespace.Name) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	entries := listAudit(t, s, ns)
	for i := range entries {
		if hasChange(entries[i], stack.RestoreChangeFrom) {
			out = append(out, entries[i])
		}
	}

	return out
}

// testSaveUpdateWithEntryAppends proves that the end of a succeeded restore
// moves the stack version and appends exactly one audit entry in the same
// transaction.
func testSaveUpdateWithEntryAppends(t *testing.T, f fixture) {
	t.Helper()

	restore, stackID := stackRestoreFixture(t, f)
	done := ended(restore, stack.StatusSucceeded)

	entry := stackRestoreEntryFor(f.ref.Namespace, stackID, done)
	if err := f.s.SaveUpdateWithEntry(t.Context(), done, f.fence, entry); err != nil {
		t.Fatalf("end the restore: %v", err)
	}

	if v := f.stackVersion(t, f.ref); v != done.Version {
		t.Fatalf("stack version after the restore = %d, want %d", v, done.Version)
	}

	got := stackRestoreEntries(t, f.s, f.ref.Namespace)
	version := strconv.FormatInt(done.Version, 10)
	if len(got) != 1 || got[0].ObjectID != stackID.String() || got[0].Version != version {
		t.Fatalf("restore entries = %+v, want the one entry of the restore", got)
	}
}

// testSaveUpdateWithEntryRefusesHostile sends each hostile entry and update
// straight to the store, as if the service had not built them. Each one is
// refused: the restore keeps running, the stack version stays, and no entry
// is stored.
func testSaveUpdateWithEntryRefusesHostile(t *testing.T, f fixture) {
	t.Helper()

	restore, stackID := stackRestoreFixture(t, f)
	before := f.stackVersion(t, f.ref)
	done := ended(restore, stack.StatusSucceeded)
	good := stackRestoreEntryFor(f.ref.Namespace, stackID, done)
	other := namespace.Name("other-" + f.ref.Namespace.String())

	cases := []struct {
		edit  func(u *stack.Update, e *audit.Entry)
		name  string
		fence namespace.Fence
	}{
		{
			name: "an entry of another namespace", fence: f.fence,
			edit: func(_ *stack.Update, e *audit.Entry) { e.Namespace = other },
		},
		{
			name: "an entry with no subject", fence: f.fence,
			edit: func(_ *stack.Update, e *audit.Entry) { e.Subject = "" },
		},
		{
			name: "an entry with a line break in the reason", fence: f.fence,
			edit: func(_ *stack.Update, e *audit.Entry) { e.Reason = "restore\nforged line" },
		},
		{
			name: "an entry of another stack", fence: f.fence,
			edit: func(_ *stack.Update, e *audit.Entry) { e.ObjectID = "stk-other" },
		},
		{
			name: "an entry of another version", fence: f.fence,
			edit: func(_ *stack.Update, e *audit.Entry) { e.Version = "99" },
		},
		{
			name: "an entry that does not name the restored version", fence: f.fence,
			edit: func(_ *stack.Update, e *audit.Entry) { e.Changes = e.Changes[1:] },
		},
		{
			name: "an entry of a denial", fence: f.fence,
			edit: func(_ *stack.Update, e *audit.Entry) { e.Outcome = audit.OutcomeDenied },
		},
		{
			name: "a failed restore", fence: f.fence,
			edit: func(u *stack.Update, _ *audit.Entry) { u.Status = stack.StatusFailed },
		},
		{
			name: "an update that is not a restore", fence: f.fence,
			edit: func(u *stack.Update, _ *audit.Entry) { u.Kind = stack.KindUpdate },
		},
		{
			name:  "a stale fence",
			fence: namespace.Fence{Namespace: f.fence.Namespace, FailoverVersion: f.fence.FailoverVersion + 1},
			edit:  func(*stack.Update, *audit.Entry) {},
		},
	}

	for _, tc := range cases {
		u, e := done, good
		e.Changes = append([]audit.Change(nil), good.Changes...)
		tc.edit(&u, &e)

		if err := f.s.SaveUpdateWithEntry(t.Context(), u, tc.fence, e); err == nil {
			t.Fatalf("%s: save err = nil, want a refusal", tc.name)
		}

		stored, err := f.s.GetUpdate(t.Context(), f.ref, restore.ID)
		if err != nil || stored.Status != stack.StatusRunning {
			t.Fatalf("%s: restore after the refusal: status %q, err %v; want running", tc.name, stored.Status, err)
		}

		if v := f.stackVersion(t, f.ref); v != before {
			t.Fatalf("%s: stack version = %d, want %d", tc.name, v, before)
		}

		if got := stackRestoreEntries(t, f.s, f.ref.Namespace); len(got) != 0 {
			t.Fatalf("%s: restore entries = %d, want 0", tc.name, len(got))
		}
	}

	if err := f.s.SaveUpdateWithEntry(t.Context(), done, f.fence, good); err != nil {
		t.Fatalf("end the restore after the refusals: %v", err)
	}
}
