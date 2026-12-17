package triggertest

import (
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
	wantErr(t, "follower", out[0].Err, runner.ErrPoolRequired)
	entries := h.Doubles.Refusals(acme)
	if len(entries) != 1 {
		t.Fatalf("got %d refusals, want one", len(entries))
	}
	checkPoolRefusal(t, entries[0], event.Version, b.ID)
}

func checkPoolRefusal(t *testing.T, e audit.Entry, version, unitID string) {
	t.Helper()
	if e.Version != version || e.Reason != "runner.pool-required" || e.Outcome != audit.OutcomeDenied ||
		e.Subject != identity.NamespaceServiceSubject(acme) || e.ObjectID != unitID {
		t.Fatalf("incorrect pool refusal: %+v", e)
	}
	for _, change := range e.Changes {
		if change.Key == "trigger" && change.New == "f1" {
			return
		}
	}
	t.Fatalf("missing trigger ID: %+v", e)
}
