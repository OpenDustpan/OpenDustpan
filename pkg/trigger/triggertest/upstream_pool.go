package triggertest

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func caseUpstreamPool(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	a, b := unit(acme, "a"), unit(acme, "b")
	follower(t, h, "f1", b, a)
	rec.FailFor(b, fmt.Errorf("private planner detail: %w", runner.ErrPoolRequired))
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}
	out, err := h.Dispatcher.Upstream(t.Context(), event)
	must(t, "upstream", err)
	if len(out) != 1 || out[0].Job != "" || len(rec.Starts()) != 0 {
		t.Fatalf("unexpected start: %+v", out)
	}
	wantErr(t, "follower", out[0].Err, trigger.ErrRunAs)
	entries := h.Doubles.Refusals(acme)
	if len(entries) != 1 {
		t.Fatalf("got %d refusals, want one", len(entries))
	}
	if entries[0].Reason != "trigger.run-as-denied" || entries[0].Version != event.Version {
		t.Fatal("wrong automatic refusal")
	}
}

func caseUpstreamPoolDenied(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	a, b := unit(acme, "a"), unit(acme, "b")
	follower(t, h, "f1", b, a)
	rec.FailFor(b, &trigger.DeniedError{
		Action: trigger.StartAction, Object: identity.NamespaceObject(acme), Cause: runner.ErrPoolRequired,
	})
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}
	out, err := h.Dispatcher.Upstream(t.Context(), event)
	must(t, "upstream", err)
	if len(out) != 1 || out[0].Job != "" || len(rec.Starts()) != 0 {
		t.Fatalf("unexpected start: %+v", out)
	}
	if !errors.Is(out[0].Err, identity.ErrDenied) {
		t.Fatalf("follower error = %v, want %v", out[0].Err, identity.ErrDenied)
	}
	entries := h.Doubles.Refusals(acme)
	for i := range entries {
		if entries[i].Reason == "runner.pool-required" {
			t.Fatalf("a denial is audited as a pool refusal: %+v", entries[i])
		}
	}
}

// caseScheduledPool checks that a due schedule slot without a runner pool
// starts no job and writes the audit entry with the code.
func caseScheduledPool(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	fence := h.Namespace(t, string(acme))
	row, past := pastSlots(t, h, fence)
	must(t, "claim", h.Store.ClaimDue(t.Context(), claimOf(row.ID, past[0]), fence, claimEntry(h.Now(t))))
	rec.FailFor(row.Unit, fmt.Errorf("private planner detail: %w", runner.ErrPoolRequired))
	id, err := h.Dispatcher.Scheduled(t.Context(), acme, row.ID, past[0])
	wantErr(t, "scheduled", err, runner.ErrPoolRequired)
	if id != "" || len(rec.Starts()) != 0 || len(rec.Jobs()) != 0 {
		t.Fatal("unexpected job")
	}
	if !nextSlot(t, h, row.ID).Equal(past[1]) {
		t.Fatal("refusal moved the next slot")
	}
	entries := h.Doubles.Refusals(acme)
	if len(entries) != 1 {
		t.Fatalf("got %d refusals, want one", len(entries))
	}
	checkPoolRefusal(t, entries[0], "", row.Unit.ID, row.ID)
}

func checkPoolRefusal(t *testing.T, e audit.Entry, version, unitID string, id trigger.ID) {
	t.Helper()
	subject := identity.NamespaceServiceSubject(acme)
	if version != "" {
		subject = followsSubject
	}
	if e.Version != version || e.Reason != "runner.pool-required" || e.Outcome != audit.OutcomeDenied ||
		e.Subject != subject || e.ObjectID != unitID {
		t.Fatalf("incorrect pool refusal: %+v", e)
	}
	for _, change := range e.Changes {
		if change.Key == "trigger" && change.New == string(id) {
			return
		}
	}
	t.Fatalf("missing trigger ID: %+v", e)
}
