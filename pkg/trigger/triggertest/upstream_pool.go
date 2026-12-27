package triggertest

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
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
	if entries[0].Reason != runAsDenied || entries[0].Version != event.Version {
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

const (
	scheduleSubject    = "system"
	scheduleTriggerKey = "trigger"
)

// caseScheduledPool checks that a due schedule slot gets the run-as refusal
// before any pool check: this trigger names no run-as principal, so the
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
	if !errors.Is(err, trigger.ErrRunAs) || errors.Is(err, runner.ErrPoolRequired) ||
		err.Error() != trigger.ErrRunAs.Error() {
		t.Fatal("want only the run-as refusal")
	}
	if id != "" || rec.startCalls() != 0 || len(rec.Starts()) != 0 {
		t.Fatal("a refused slot must return no job and make no start attempt")
	}

	var want audit.Entry
	want.At, want.Namespace, want.Subject = at(0), acme, scheduleSubject
	want.Action, want.Object, want.ObjectID = string(trigger.StartAction), a.String(), a.ID
	want.Channel, want.Kind = audit.ChannelAPI, audit.KindChange
	want.Outcome, want.Reason = audit.OutcomeDenied, runAsDenied
	want.Changes = []audit.Change{{Key: scheduleTriggerKey, Old: nil, New: "s1", Layer: "", TakesEffect: ""}}

	h.Doubles.mu.Lock()
	defer h.Doubles.mu.Unlock()
	if !reflect.DeepEqual(h.Doubles.audited, map[namespace.Name][]audit.Entry{acme: {want}}) {
		t.Fatal("want only the exact run-as denial for the scheduled trigger")
	}
}

// checkScheduleRefusal checks the audit entry of a refused schedule start: a
// denied start by no principal that the server makes, with the reason of the
// run-as refusal, that names the trigger.
func checkScheduleRefusal(t *testing.T, e audit.Entry, id trigger.ID) {
	t.Helper()
	if e.Reason != runAsDenied || e.Outcome != audit.OutcomeDenied ||
		e.Subject != scheduleSubject || e.Action != string(trigger.StartAction) || e.Version != "" {
		t.Fatalf("incorrect schedule refusal: %+v", e)
	}
	for _, change := range e.Changes {
		if change.Key == scheduleTriggerKey && change.New == string(id) {
			return
		}
	}
	t.Fatalf("missing trigger ID: %+v", e)
}
