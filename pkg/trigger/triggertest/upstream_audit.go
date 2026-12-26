package triggertest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

const runAsDenied = "trigger.run-as-denied"

var (
	errFirstAudit = errors.New("first failed refusal write")
	errLastAudit  = errors.New("last failed refusal write")
	errFenceDown  = errors.New("the fence of the namespace is down")
)

// refusalLog fails the attempts whose index is in fails.
type refusalLog struct {
	log      *Doubles
	fences   trigger.Fences
	fails    map[int]error
	attempts []audit.Entry
}

func (l *refusalLog) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	l.attempts = append(l.attempts, e)
	if err := l.fails[len(l.attempts)-1]; err != nil {
		return audit.Entry{}, err
	}
	return l.log.Append(ctx, fence, e)
}

func caseAuditFailure(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	checkAuditFailure(t, h, rec, auditFailure{
		fails:    map[int]error{0: errFirstAudit, 2: errLastAudit},
		attempts: []string{"b", "c", "d"}, ids: []trigger.ID{"f1", "f2", "f3"},
	})
}

// downFences is a fence reader that fails, so no refusal reaches the log.
type downFences struct{}

func (downFences) Fence(context.Context, namespace.Name) (namespace.Fence, error) {
	var none namespace.Fence
	return none, errFenceDown
}

func caseAuditFenceFailure(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	a := unit(acme, "a")
	follower(t, h, "f1", unit(acme, "b"), a)
	follower(t, h, "f2", unit(acme, "c"), a)
	log := &refusalLog{log: h.Doubles, fences: downFences{}, fails: nil, attempts: nil}
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}
	out, err := auditedUpstream(t, h, rec, log, event)
	wantErr(t, "upstream", err, errFenceDown)
	wantErr(t, "upstream", err, trigger.ErrRunAs)
	if !slices.Equal(idsOf(out), []trigger.ID{"f1", "f2"}) || len(rec.Starts()) != 0 || len(log.attempts) != 0 {
		t.Fatal("want both followers refused, with no start and no entry")
	}
	for _, o := range out {
		if !errors.Is(o.Err, errFenceDown) || !errors.Is(o.Err, trigger.ErrRunAs) {
			t.Fatalf("wrong outcome for %s: %v", o.Trigger, o.Err)
		}
	}
}

// auditedUpstream gives event to a dispatcher with the log and its fences.
func auditedUpstream(
	t *testing.T, h Harness, rec *Recorder, log *refusalLog, event trigger.Applied,
) ([]trigger.Outcome, error) {
	t.Helper()
	d, err := trigger.NewDispatcher(trigger.DispatcherConfig{
		Follows: selectedService{Doubles: h.Doubles, AdminOnly: identity.AdminOnly{}},
		Store:   selectedStore{Store: h.Store, d: h.Doubles}, Starter: rec, Savers: h.Doubles,
		Units: h.Doubles, Audit: log, Fences: log.fences,
		Versions: h.Doubles, Now: func() time.Time { return at(0) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return d.Upstream(t.Context(), event)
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
	checkAuditFailure(t, h, rec, auditFailure{
		fails:    map[int]error{0: errFirstAudit, 1: errLastAudit},
		attempts: []string{"b", "c"}, ids: []trigger.ID{"f1", "f2", "f3", "f4"},
	})
}

// auditFailure is an event with failed audit writes: the attempts that fail,
// the units of all attempts and the triggers of all outcomes.
type auditFailure struct {
	fails    map[int]error
	attempts []string
	ids      []trigger.ID
}

func checkAuditFailure(t *testing.T, h Harness, rec *Recorder, want auditFailure) {
	t.Helper()
	a := unit(acme, "a")
	follower(t, h, "f3", unit(acme, "d"), a)
	follower(t, h, "f1", unit(acme, "b"), a)
	follower(t, h, "f2", unit(acme, "c"), a)
	fences := scheduleFence{fence: h.Namespace(t, string(acme))}
	log := &refusalLog{log: h.Doubles, fences: fences, fails: want.fails, attempts: nil}
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}
	out, err := auditedUpstream(t, h, rec, log, event)
	wantErr(t, "upstream", err, errFirstAudit)
	wantErr(t, "upstream", err, errLastAudit)
	wantErr(t, "upstream", err, trigger.ErrRunAs)
	if !slices.Equal(idsOf(out), want.ids) || len(rec.Starts()) != 0 {
		t.Fatal("want ordered outcomes and no starts")
	}
	checkAuditOutcomes(t, out, want)
	var parts []string
	for _, i := range slices.Sorted(maps.Keys(want.fails)) {
		parts = append(parts, " "+string(want.ids[i])+": ", fmt.Sprint(want.fails[i]))
	}
	if len(want.attempts) < len(out) {
		parts = append(parts, errVersionsDown.Error())
	} else if errors.Is(err, errVersionsDown) {
		t.Fatal("wrong final version error")
	}
	checkErrorParts(t, err, parts)
	if len(log.attempts) != len(want.attempts) ||
		len(h.Doubles.Refusals(acme)) != len(want.attempts)-len(want.fails) {
		t.Fatal("want one attempt per refusal and no entry for a failed write")
	}
	checkAuditEntries(t, log.attempts, want.attempts, event.Version, want.ids)
}

// checkErrorParts checks that the error of the event holds each part one time
// and in order: the failed writes as the followers come, then a stop.
func checkErrorParts(t *testing.T, err error, parts []string) {
	t.Helper()
	text := err.Error()
	last := -1
	for _, part := range parts {
		at := strings.Index(text, part)
		if at <= last || strings.Count(text, part) != 1 {
			t.Fatalf("want %q one time and in order in: %s", part, text)
		}
		last = at
	}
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

func checkAuditOutcomes(t *testing.T, out []trigger.Outcome, want auditFailure) {
	t.Helper()
	for i, o := range out {
		refused := i < len(want.attempts)
		if o.Job != "" || errors.Is(o.Err, trigger.ErrRunAs) != refused ||
			errors.Is(o.Err, errVersionsDown) == refused {
			t.Fatalf("wrong outcome for %s: %v", o.Trigger, o.Err)
		}
		for _, failure := range []error{errFirstAudit, errLastAudit} {
			if own := want.fails[i]; errors.Is(o.Err, failure) != (own != nil && errors.Is(own, failure)) {
				t.Fatalf("wrong audit failure for %s: %v", o.Trigger, o.Err)
			}
		}
	}
}
