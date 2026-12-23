package tfe_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// recordGuard allows each write with the decision record record.
type recordGuard struct {
	record gate.RecordID
}

func (g recordGuard) GuardStateWrite(context.Context, gate.StateWrite) (gate.Decision, error) {
	return gate.Decision{
		Record: g.record, Result: gate.ResultAllow, Requirements: nil, Warnings: nil, AutoApply: false,
		Basis: "", Revision: "",
	}, nil
}

// GuardStateStart answers as GuardStateWrite does.
func (g recordGuard) GuardStateStart(
	ctx context.Context, w gate.StateWrite, _ string,
) (gate.Decision, error) {
	return g.GuardStateWrite(ctx, w)
}

// GuardJobWrite implements stategate.Guard with the answer of GuardStateWrite.
func (g recordGuard) GuardJobWrite(ctx context.Context, w gate.StateWrite) error {
	_, err := g.GuardStateWrite(ctx, w)

	return err
}

// entryWorkspaces keeps the template of the audit entry that each restore
// gets.
type entryWorkspaces struct {
	*writeCounter

	mu      sync.Mutex
	entries []audit.Entry
}

// keepEntry keeps the template e in w.
func keepEntry(w *entryWorkspaces, e audit.Entry) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.entries = append(w.entries, e)
}

func (w *entryWorkspaces) Restore(
	ctx context.Context, id workspace.ID, from workspace.StateVersionID, by string, e audit.Entry,
) (workspace.StateVersion, error) {
	keepEntry(w, e)

	return w.writeCounter.Restore(ctx, id, from, by, e)
}

func (w *entryWorkspaces) RestoreExpecting(
	ctx context.Context, id workspace.ID, from workspace.StateVersionID, by string,
	want workspace.ExpectedRestore,
) (workspace.StateVersion, error) {
	keepEntry(w, want.Entry)

	return w.writeCounter.RestoreExpecting(ctx, id, from, by, want)
}

func (w *entryWorkspaces) ReadRollbackChange(
	context.Context, workspace.ID, workspace.StateVersionID,
) (workspace.RollbackChange, error) {
	return workspace.RollbackChange{Current: "sv-test123", Resources: 1, Removed: nil, Encrypted: false}, nil
}

// TestRestoreGivesTheEntryTemplate proves that the handler gives the workspace
// service the template of the audit entry of the restore: a change of
// unit:write by the caller in the namespace of the unit, with the decision
// record of the gates when they wrote one, and with no gate-decision change
// when they did not.
func TestRestoreGivesTheEntryTemplate(t *testing.T) {
	t.Parallel()

	for _, record := range []gate.RecordID{"dec-restore-1", ""} {
		ws := &entryWorkspaces{writeCounter: newWriteCounter(), mu: sync.Mutex{}, entries: nil}

		rec := serveGuarded(t, newGuardedHandler(t, ws, recordGuard{record: record}), restoreRoute())
		if rec.Code != http.StatusOK || len(ws.entries) != 1 {
			t.Fatalf("record %q: restore answers %d with %d entries, want 200 and 1: %s",
				record, rec.Code, len(ws.entries), rec.Body)
		}

		checkRestoreTemplateEntry(t, ws.entries[0], record)
	}
}

// checkRestoreTemplateEntry fails t unless e is a change of unit:write by the
// caller that names the decision record record, or no decision when record is
// empty.
func checkRestoreTemplateEntry(t *testing.T, e audit.Entry, record gate.RecordID) {
	t.Helper()

	if !isCallerChange(e) {
		t.Fatalf("record %q: template = %+v, want a change of unit:write by the caller", record, e)
	}

	var got []string

	for _, c := range e.Changes {
		if c.Key == "gate-decision" {
			got = append(got, c.New)
		}
	}

	want := []string{}
	if record != "" {
		want = []string{string(record)}
	}

	if !slices.Equal(got, want) && (len(got) != 0 || len(want) != 0) {
		t.Fatalf("gate-decision changes = %v, want %v", got, want)
	}
}

// isCallerChange reports whether e is a change of unit:write with the
// outcome success that names a caller, a namespace and an object.
func isCallerChange(e audit.Entry) bool {
	return e.Action == string(identity.ActionUnitWrite) && e.Kind == audit.KindChange &&
		e.Outcome == audit.OutcomeSuccess && e.Subject != "" && e.Namespace.String() != "" && e.Object != ""
}
