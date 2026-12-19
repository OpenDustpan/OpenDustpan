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

// caseScheduledPool checks that a due schedule slot gets the run-as refusal
// before any pool check: a schedule trigger has no run-as principal, so the
// starter is not called and the entry is the entry of the run-as refusal.
func caseScheduledPool(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	a := unit(acme, "a")
	must(
		t,
		"put",
		h.Store.Put(t.Context(), scheduleTrigger("s1", a), h.Namespace(t, string(acme)), auditOf("trigger:put")),
	)
	rec.FailFor(a, fmt.Errorf("private planner detail: %w", runner.ErrPoolRequired))
	id, err := h.Dispatcher.Scheduled(t.Context(), acme, "s1", nextSlot(t, h, "s1"))
	wantErr(t, "scheduled", err, trigger.ErrRunAs)
	if errors.Is(err, runner.ErrPoolRequired) {
		t.Fatalf("scheduled = %v, want the run-as refusal and not the pool refusal", err)
	}
	if id != "" || len(rec.Starts()) != 0 {
		t.Fatalf("unexpected start: %q", id)
	}
	entries := h.Doubles.Refusals(acme)
	if len(entries) != 1 {
		t.Fatalf("got %d refusals, want one", len(entries))
	}
	checkScheduleRefusal(t, entries[0], "s1")
}

// checkScheduleRefusal checks the audit entry of a refused schedule start: a
// denied start by no principal that the server makes, with the reason of the
// run-as refusal, that names the trigger.
func checkScheduleRefusal(t *testing.T, e audit.Entry, id trigger.ID) {
	t.Helper()
	if e.Reason != "trigger.run-as-denied" || e.Outcome != audit.OutcomeDenied ||
		e.Subject != "system" || e.Action != string(trigger.StartAction) || e.Version != "" {
		t.Fatalf("incorrect schedule refusal: %+v", e)
	}
	for _, change := range e.Changes {
		if change.Key == "trigger" && change.New == string(id) {
			return
		}
	}
	t.Fatalf("missing trigger ID: %+v", e)
}
