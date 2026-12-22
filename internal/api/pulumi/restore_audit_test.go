package pulumi_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// restoreTemplate returns the template of the audit entry of a restore of the
// stack ref, as the handler fills it from a request.
func restoreTemplate(ref stack.Ref) audit.Entry {
	return audit.Entry{
		At:            time.Time{},
		Namespace:     ref.Namespace,
		Subject:       "tester",
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(identity.ActionUnitWrite),
		Object:        "pulumi:" + ref.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "pulumi-test",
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
		PrincipalKind: string(identity.KindPerson),
		JobID:         "",
		Origin:        nil,
	}
}

// TestRestoreRouteWritesOneEntry proves that the restore route ends the
// restore with one audit entry of unit:write by the caller, which names the
// decision record of the gates when they wrote one, and no gate-decision
// change when they did not.
func TestRestoreRouteWritesOneEntry(t *testing.T) {
	t.Parallel()

	for _, record := range []gate.RecordID{"dec-restore-1", ""} {
		guard := newStateGuard(gate.ResultAllow, nil)
		guard.decision.Record = record

		f := guardedFixture(t, guard)
		seedRestoreVersion(t, f)

		status, body := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/restore/1", ""))
		if status != http.StatusOK {
			t.Fatalf("record %q: restore answers %d, want 200: %s", record, status, body)
		}

		entries := restoresOf(f)
		if len(entries) != 1 {
			t.Fatalf("record %q: restore entries = %d, want 1", record, len(entries))
		}

		checkRestoreRouteEntry(t, entries[0], record)
	}
}

// TestRefusedRestoreRouteWritesNoEntry proves that a restore that the
// state.write admission refuses writes no restore entry.
func TestRefusedRestoreRouteWritesNoEntry(t *testing.T) {
	t.Parallel()

	f := guardedFixture(t, newStateGuard(gate.ResultAllow, errGuardDown))
	seedRestoreVersion(t, f)

	status, _ := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/restore/1", ""))
	if status == http.StatusOK {
		t.Fatal("restore with a failed guard answers 200, want a refusal")
	}

	if entries := restoresOf(f); len(entries) != 0 {
		t.Fatalf("refused restore entries = %d, want 0", len(entries))
	}
}

// restoresOf returns the restore entries that the update store of f holds.
func restoresOf(f updateFixture) []audit.Entry {
	f.mem.mu.Lock()
	defer f.mem.mu.Unlock()

	return slices.Clone(f.mem.restores)
}

// checkRestoreRouteEntry fails t unless e is a change of unit:write by tester
// on the stack acme/web/prod that names the decision record record, or no
// decision when record is empty.
func checkRestoreRouteEntry(t *testing.T, e audit.Entry, record gate.RecordID) {
	t.Helper()

	if e.Action != string(identity.ActionUnitWrite) || e.Kind != audit.KindChange ||
		e.Outcome != audit.OutcomeSuccess || e.Subject != "tester" || e.Object != "pulumi:acme/web/prod" {
		t.Fatalf("record %q: entry = %+v, want a change of unit:write by tester", record, e)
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
