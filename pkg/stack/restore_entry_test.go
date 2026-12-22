package stack_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// restoreTemplate returns the template of the audit entry of a restore of the
// stack ref, as the Pulumi adapter fills it from a request.
func restoreTemplate(ref stack.Ref) audit.Entry {
	return audit.Entry{
		At:            time.Time{},
		Namespace:     ref.Namespace,
		Subject:       "bob@example.com",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "unit:write",
		Object:        "pulumi:" + ref.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "stack-test",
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

// TestRestoreWritesOneEntry proves that a restore ends with one audit entry
// that names the stack ID, the version that the restore copied, the new
// version and the update, and that keeps the changes of the template.
func TestRestoreWritesOneEntry(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)

	finishVersion(t, f, `{"v":1}`)
	finishVersion(t, f, `{"v":2}`)

	tmpl := restoreTemplate(f.ref)
	tmpl.Changes = []audit.Change{{Key: "gate-decision", Old: nil, New: "dec-1", Layer: "", TakesEffect: ""}}

	done, err := f.svc.Restore(t.Context(), f.ref, 1, "bob@example.com", tmpl)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}

	st, err := f.store.GetStack(t.Context(), f.ref)
	if err != nil {
		t.Fatalf("get stack: %v", err)
	}

	got := restoreEntriesOf(f.store)
	if len(got) != 1 {
		t.Fatalf("restore entries = %d, want 1", len(got))
	}

	e := got[0]
	if e.ObjectID != st.ID.String() || e.Version != "3" || e.Subject != "bob@example.com" ||
		e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess || !e.At.Equal(done.EndedAt) {
		t.Fatalf("restore entry = %+v, want the entry of the restore", e)
	}

	checkChanges(t, e, map[string]string{
		stack.RestoreChangeFrom:    "1",
		stack.RestoreChangeVersion: "3",
		stack.RestoreChangeUpdate:  done.ID.String(),
		"gate-decision":            "dec-1",
	})
}

// TestRestoreRefusedWritesNoEntry proves that a restore of a version with no
// state writes no audit entry.
func TestRestoreRefusedWritesNoEntry(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)

	finishVersion(t, f, `{"v":1}`)

	if _, err := f.svc.Restore(t.Context(), f.ref, 2, "bob@example.com", restoreTemplate(f.ref)); !errors.Is(
		err, stack.ErrNoState,
	) {
		t.Fatalf("restore err = %v, want ErrNoState", err)
	}

	if got := restoreEntriesOf(f.store); len(got) != 0 {
		t.Fatalf("restore entries = %d, want 0", len(got))
	}
}

// TestRestoreRefusesHostileTemplate sends each hostile template straight to
// the service. Each one fails with audit.ErrInvalidEntry before any update
// exists: the stack version stays and no entry is written.
func TestRestoreRefusesHostileTemplate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		edit func(e *audit.Entry)
		name string
	}{
		{name: "another namespace", edit: func(e *audit.Entry) { e.Namespace = namespace.Name("other") }},
		{name: "another unit ID", edit: func(e *audit.Entry) { e.ObjectID = "stk-other" }},
		{name: "a denial", edit: func(e *audit.Entry) { e.Outcome = audit.OutcomeDenied }},
		{name: "a security entry", edit: func(e *audit.Entry) { e.Kind = audit.KindSecurity }},
		{name: "no subject", edit: func(e *audit.Entry) { e.Subject = "" }},
		{name: "a line break in the object", edit: func(e *audit.Entry) { e.Object += "\nforged" }},
		{name: "a line break in the reason", edit: func(e *audit.Entry) { e.Reason = "restore\nforged line" }},
		{name: "a change with no key", edit: func(e *audit.Entry) {
			e.Changes = []audit.Change{{Key: "", Old: nil, New: "x", Layer: "", TakesEffect: ""}}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)

			finishVersion(t, f, `{"v":1}`)

			e := restoreTemplate(f.ref)
			tc.edit(&e)

			if _, err := f.svc.Restore(t.Context(), f.ref, 1, "bob@example.com", e); !errors.Is(
				err, audit.ErrInvalidEntry,
			) {
				t.Fatalf("restore err = %v, want audit.ErrInvalidEntry", err)
			}

			if got := restoreEntriesOf(f.store); len(got) != 0 {
				t.Fatalf("restore entries = %d, want 0", len(got))
			}

			history, err := f.svc.History(t.Context(), f.ref, stack.Page{Limit: 10, Offset: 0})
			if err != nil || len(history) != 1 {
				t.Fatalf("history = %d updates, %v; want the 1 update before the refusal", len(history), err)
			}
		})
	}
}

// TestCheckRestoreEntryRefusesHostileEntries sends each hostile entry and
// update straight to the check that the stores run in their transaction, as
// if the service had not built the entry.
func TestCheckRestoreEntryRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	const stackID = stack.ID("stk-one")

	var good stack.Update

	good.Kind, good.Status, good.Version, good.RestoredFrom, good.ID = stack.KindRestore, stack.StatusSucceeded, 3, 1, "upd-1"
	entry := func() audit.Entry {
		e := restoreTemplate(stack.Ref{Namespace: "acme", Project: "web", Stack: "prod"})
		e.ObjectID = stackID.String()
		e.Version = strconv.FormatInt(good.Version, 10)
		e.Changes = []audit.Change{{Key: stack.RestoreChangeFrom, Old: nil, New: "1", Layer: "", TakesEffect: ""}}

		return e
	}

	if err := stack.CheckRestoreEntry(good, stackID, entry()); err != nil {
		t.Fatalf("check of the entry of the restore: %v", err)
	}

	cases := []struct {
		edit func(u *stack.Update, e *audit.Entry)
		name string
	}{
		{name: "an update of kind update", edit: func(u *stack.Update, _ *audit.Entry) { u.Kind = stack.KindUpdate }},
		{name: "a failed restore", edit: func(u *stack.Update, _ *audit.Entry) { u.Status = stack.StatusFailed }},
		{name: "a restore of no version", edit: func(u *stack.Update, _ *audit.Entry) { u.RestoredFrom = 0 }},
		{name: "a denial", edit: func(_ *stack.Update, e *audit.Entry) { e.Outcome = audit.OutcomeDenied }},
		{name: "a security entry", edit: func(_ *stack.Update, e *audit.Entry) { e.Kind = audit.KindSecurity }},
		{name: "another stack", edit: func(_ *stack.Update, e *audit.Entry) { e.ObjectID = "stk-other" }},
		{name: "another version", edit: func(_ *stack.Update, e *audit.Entry) { e.Version = "2" }},
		{name: "another source version", edit: func(_ *stack.Update, e *audit.Entry) { e.Changes[0].New = "2" }},
		{name: "no source version", edit: func(_ *stack.Update, e *audit.Entry) { e.Changes = nil }},
	}

	for _, tc := range cases {
		u, e := good, entry()
		tc.edit(&u, &e)

		if err := stack.CheckRestoreEntry(u, stackID, e); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Errorf("%s: err = %v, want audit.ErrInvalidEntry", tc.name, err)
		}
	}
}
