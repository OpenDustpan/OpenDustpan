package workspace_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoreTemplate returns the template of the audit entry of a restore of w,
// as the TFE adapter fills it from a request.
func restoreTemplate(w workspace.Workspace) audit.Entry {
	return audit.Entry{
		At:            time.Time{},
		Namespace:     w.Ref.Namespace,
		Subject:       "alice",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "unit:write",
		Object:        "opentofu:" + w.Ref.Namespace.String() + "/" + w.Ref.Name.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "workspace-test",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "person",
		JobID:         "",
		Origin:        nil,
	}
}

// expectedRestore returns what RestoreExpecting needs to restore in w while
// current is the current version.
func expectedRestore(w workspace.Workspace, current workspace.StateVersionID) workspace.ExpectedRestore {
	return workspace.ExpectedRestore{Current: current, Entry: restoreTemplate(w)}
}

// checkChanges fails t unless e has each change of want with its new value.
func checkChanges(t *testing.T, e audit.Entry, want map[string]string) {
	t.Helper()

	for key, value := range want {
		if v, ok := changeOf(e, key); !ok || v != value {
			t.Errorf("change %s = %q (%v), want %q", key, v, ok, value)
		}
	}
}

// changeOf returns the new value of the change key of e, and false when e has
// no such change.
func changeOf(e audit.Entry, key string) (string, bool) {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New, true
		}
	}

	return "", false
}

// TestRestoreWritesOneEntry proves that a restore commits one audit entry with
// the new version: it names the unit ID, the version that the restore copied
// and the new version, and it keeps the changes of the template. A retried
// restore writes no second entry.
func TestRestoreWritesOneEntry(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	mustLock(t, f, "alice")

	first := pushVersion(t, f, 1, "{\"v\":1}")

	mustUnlock(t, f)

	*f.now = f.now.Add(time.Second)

	tmpl := restoreTemplate(f.ws)
	tmpl.Changes = []audit.Change{{Key: "gate-decision", Old: nil, New: "dec-1", Layer: "", TakesEffect: ""}}

	restored, err := f.svc.Restore(ctx, f.ws.ID, first.ID, "alice", tmpl)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}

	if _, err := f.svc.Restore(ctx, f.ws.ID, first.ID, "alice", tmpl); err != nil {
		t.Fatalf("retried restore: %v", err)
	}

	got := restoreEntriesOf(f.store)
	if len(got) != 1 {
		t.Fatalf("restore entries = %d, want 1", len(got))
	}

	e := got[0]
	if e.ObjectID != f.ws.ID.String() || e.Version != restored.ID.String() || e.Subject != "alice" ||
		e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess || e.At.IsZero() {
		t.Fatalf("restore entry = %+v, want the entry of the restore", e)
	}

	checkChanges(t, e, map[string]string{
		workspace.RestoreChangeFrom:    first.ID.String(),
		workspace.RestoreChangeVersion: restored.ID.String(),
		"gate-decision":                "dec-1",
	})
}

// TestRestoreRefusedWritesNoEntry proves that a restore that the lock refuses
// writes no audit entry.
func TestRestoreRefusedWritesNoEntry(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	mustLock(t, f, "alice")

	first := pushVersion(t, f, 1, "{\"v\":1}")

	mustUnlock(t, f)
	mustLock(t, f, "bob")

	_, err := f.svc.Restore(t.Context(), f.ws.ID, first.ID, "alice", restoreTemplate(f.ws))
	if !errors.Is(err, workspace.ErrLockedByOther) {
		t.Fatalf("restore: %v, want ErrLockedByOther", err)
	}

	if got := restoreEntriesOf(f.store); len(got) != 0 {
		t.Fatalf("restore entries = %d, want 0", len(got))
	}
}

// TestRestoreRefusesHostileTemplate sends each hostile template straight to
// the service. Each one fails with audit.ErrInvalidEntry before the restore
// writes anything: no pending version, no entry, and the current version
// stays.
func TestRestoreRefusesHostileTemplate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		edit func(e *audit.Entry)
		name string
	}{
		{name: "another namespace", edit: func(e *audit.Entry) { e.Namespace = namespace.Name("other") }},
		{name: "another unit ID", edit: func(e *audit.Entry) { e.ObjectID = "ws-other" }},
		{name: "a denial", edit: func(e *audit.Entry) { e.Outcome = audit.OutcomeDenied }},
		{name: "a security entry", edit: func(e *audit.Entry) { e.Kind = audit.KindSecurity }},
		{name: "no subject", edit: func(e *audit.Entry) { e.Subject = "" }},
		{name: "a line break in the object", edit: func(e *audit.Entry) { e.Object += "\nforged" }},
		{name: "a change with no key", edit: func(e *audit.Entry) {
			e.Changes = []audit.Change{{Key: "", Old: nil, New: "x", Layer: "", TakesEffect: ""}}
		}},
		{name: "a line break in the reason", edit: func(e *audit.Entry) { e.Reason = "restore\nforged line" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			mustLock(t, f, "alice")

			first := pushVersion(t, f, 1, "{\"v\":1}")
			second := pushVersion(t, f, 2, "{\"v\":2}")

			mustUnlock(t, f)

			e := restoreTemplate(f.ws)
			tc.edit(&e)

			_, err := f.svc.Restore(t.Context(), f.ws.ID, first.ID, "alice", e)
			if !errors.Is(err, audit.ErrInvalidEntry) {
				t.Fatalf("restore: %v, want audit.ErrInvalidEntry", err)
			}

			if got := restoreEntriesOf(f.store); len(got) != 0 {
				t.Fatalf("restore entries = %d, want 0", len(got))
			}

			checkCurrentID(t, f, second.ID)
			checkHistoryTotal(t, f, 2)

			// The refusal came before the restore wrote anything: the store
			// holds no pending version of the restore either.
			f.store.mu.Lock()
			versions := len(f.store.versions)
			f.store.mu.Unlock()

			if versions != 2 {
				t.Fatalf("stored versions = %d, want the 2 versions before the refusal", versions)
			}
		})
	}
}
