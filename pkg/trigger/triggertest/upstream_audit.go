package triggertest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

const runAsDenied = "trigger.run-as-denied"

var errSecondAudit = errors.New("second refusal write failed")

type refusalLog struct {
	log      *Doubles
	attempts []audit.Entry
}

func (l *refusalLog) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	l.attempts = append(l.attempts, e)
	const second = 2
	if len(l.attempts) == second {
		return audit.Entry{}, errSecondAudit
	}
	return l.log.Append(ctx, fence, e)
}

func caseAuditFailure(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	checkAuditFailure(t, h, rec, []string{"b", "c", "d"}, []trigger.ID{"f1", "f2", "f3"})
}

func caseAuditBeforeStop(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	follower(t, h, "f4", unit(acme, "e"), unit(acme, "a"))
	const fourthRead = 4
	// The first read checks the event. The fourth checks the third follower.
	h.Doubles.versionsErr = func(_ graph.Unit, n int) error {
		if n == fourthRead {
			return errVersionsDown
		}
		return nil
	}
	checkAuditFailure(t, h, rec, []string{"b", "c"}, []trigger.ID{"f1", "f2", "f3", "f4"})
}

func checkAuditFailure(t *testing.T, h Harness, rec *Recorder, attempts []string, ids []trigger.ID) {
	t.Helper()
	a := unit(acme, "a")
	follower(t, h, "f3", unit(acme, "d"), a)
	follower(t, h, "f1", unit(acme, "b"), a)
	follower(t, h, "f2", unit(acme, "c"), a)
	log := &refusalLog{log: h.Doubles, attempts: nil}
	d, err := trigger.NewDispatcher(trigger.DispatcherConfig{
		Follows: h.Doubles, Store: selectedStore{h.Store}, Starter: rec, Savers: h.Doubles,
		Units: h.Doubles, Audit: log, Fences: scheduleFence{fence: h.Namespace(t, string(acme))},
		Versions: h.Doubles, Now: func() time.Time { return at(0) },
	})
	if err != nil {
		t.Fatal(err)
	}
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}
	out, err := d.Upstream(t.Context(), event)
	wantErr(t, "upstream", err, errSecondAudit)
	wantErr(t, "upstream", err, trigger.ErrRunAs)
	if !slices.Equal(idsOf(out), ids) || len(rec.Starts()) != 0 {
		t.Fatal("want ordered outcomes and no starts")
	}
	checkAuditOutcomes(t, out, err, len(attempts))
	if len(log.attempts) != len(attempts) || len(h.Doubles.Refusals(acme)) != len(attempts)-1 {
		t.Fatal("want one attempt per refusal and one failed write")
	}
	checkAuditEntries(t, log.attempts, attempts, event.Version, ids)
}

func checkAuditEntries(t *testing.T, entries []audit.Entry, attempts []string, version string, ids []trigger.ID) {
	t.Helper()
	for i, id := range attempts {
		e := &entries[i]
		if e.Namespace != acme || e.ObjectID != id || e.Object != unit(acme, id).String() ||
			e.Version != version || e.Subject != followsSubject || e.Action != string(trigger.StartAction) ||
			e.Reason != runAsDenied || e.Outcome != audit.OutcomeDenied || e.JobID != "" {
			t.Fatalf("wrong refusal for %s", id)
		}
		checkTriggerChange(t, e.Changes, ids[i])
	}
}

func checkTriggerChange(t *testing.T, changes []audit.Change, id trigger.ID) {
	t.Helper()
	if len(changes) != 1 || changes[0].Key != "trigger" || changes[0].New != string(id) {
		t.Fatalf("wrong trigger for %s", id)
	}
}

func checkAuditOutcomes(t *testing.T, out []trigger.Outcome, err error, refused int) {
	t.Helper()
	if errors.Is(err, errVersionsDown) != (refused < len(out)) {
		t.Fatal("wrong final version error")
	}
	for i, o := range out {
		if o.Job != "" || errors.Is(o.Err, errSecondAudit) != (i == 1) ||
			errors.Is(o.Err, trigger.ErrRunAs) != (i < refused) || errors.Is(o.Err, errVersionsDown) != (i >= refused) {
			t.Fatalf("wrong outcome for %s: %v", o.Trigger, o.Err)
		}
	}
}
