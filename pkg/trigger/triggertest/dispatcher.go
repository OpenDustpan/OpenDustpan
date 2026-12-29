package triggertest

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cron"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func dispatcherCases() []suiteCase {
	return []suiteCase{
		{"dispatcher: upstream refuses each enabled follower", caseUpstream},
		{"dispatcher: audit failure on the second follower", caseAuditFailure},
		{"dispatcher: a failed fence read of a refusal", caseAuditFenceFailure},
		{"dispatcher: audit failure before a final version read fails", caseAuditBeforeStop},
		{"dispatcher: a second upstream event for one apply starts nothing new", caseUpstreamRepeat},
		{"dispatcher: upstream starts nothing for a unit that nothing follows", caseUpstreamNoFollowers},
		{"dispatcher: upstream refuses a state version that is not a final version of the unit", caseUpstreamMismatch},
		{"dispatcher: a newer final version during the first binding check stops all starts", caseNewFinalBeforeStart},
		{"dispatcher: a newer final version between followers stops later starts", caseNewFinalDuringFanout},
		{
			"dispatcher: upstream refuses a version that is not final for a unit that nothing follows",
			caseUpstreamMismatchNoFollowers,
		},
		{"dispatcher: a failed first read of the final version starts nothing", caseUpstreamReadFails},
		{"dispatcher: a failed read of the final version before a start stops the starts", caseRecheckReadFails},
		{"dispatcher: upstream refuses an invalid event", caseUpstreamInvalid},
		{"dispatcher: a starter error cannot mask the run-as refusal", caseUpstreamPartial},
		{"dispatcher: upstream without a runner pool starts no job, and the refusal is audited", caseUpstreamPool},
		{
			"dispatcher: upstream denies before the pool check",
			caseUpstreamPoolDenied,
		},
		{
			"dispatcher: a schedule slot without a run-as principal gets one refusal before the pool check",
			caseScheduledPool,
		},
		{"dispatcher: scheduled starts the plan of one slot once", caseScheduled},
		{"dispatcher: scheduled refuses an invalid trigger or foreign slot", caseScheduledRefusals},
		{"dispatcher: manual fire after eleven edges", caseManualDeepChain},
		{"dispatcher: manual fire in a restored cycle", caseManualRestoredCycle},
		{"dispatcher: manual starts the plan of any kind for the caller", caseManual},
		{"dispatcher: manual refuses a trigger that is off or unknown", caseManualRefusals},
		{"dispatcher: a stored row that no longer validates starts no plan", caseInvalidRow},
		{"dispatcher: a start that the job service refuses is an error and no start", caseStartRefused},
		{"dispatcher: a follows refusal names the service and a manual plan uses the caller", caseStartActor},
		{"dispatcher: a manual fire passes its code location, and no other start has one", caseStartLocation},
		{"dispatcher: a saver that lost access gets no start, and the refusal is audited", caseSaverRevoked},
		{"dispatcher: the check follows the last saver, not the first", caseSaverReplaced},
		{"dispatcher: a manual fire honors the key of the caller across a minute boundary", caseManualKey},
		{"dispatcher: a manual fire passes the request to the starter", caseManualRequest},
		{"dispatcher: a subject that a new principal reuses gets no start", caseSaverReused},
	}
}

// follower makes the follows trigger id of f on src.
func follower(t *testing.T, h Harness, id trigger.ID, f, src graph.Unit) {
	t.Helper()

	fence := h.Namespace(t, string(f.Namespace))
	must(t, "put "+string(id), h.Store.Put(t.Context(), followsTrigger(id, f, src), fence, auditOf("trigger:put")))
}

// idsOf returns the trigger IDs of out, in order.
func idsOf(out []trigger.Outcome) []trigger.ID {
	ids := make([]trigger.ID, 0, len(out))
	for i := range out {
		ids = append(ids, out[i].Trigger)
	}

	return ids
}

func caseUpstream(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b, c, d := unit(acme, "a"), unit(acme, "b"), unit(acme, "c"), unit(acme, "d")

	follower(t, h, "f2", c, a)
	follower(t, h, "f1", b, a)
	follower(t, h, "f3", d, b)

	off := followsTrigger("f4", unit(acme, "e"), a)
	off.Enabled = false

	must(t, "put off", h.Store.Put(t.Context(), off, h.Namespace(t, string(acme)), auditOf("trigger:put")))

	applied := h.Doubles.Final(t, a)

	out, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: applied})
	must(t, "upstream", err)

	ids := idsOf(out)
	if !slices.Equal(ids, []trigger.ID{"f1", "f2"}) {
		t.Fatalf("outcomes = %+v, want f1 and f2 in order", out)
	}

	if len(rec.Starts()) != 0 {
		t.Fatal("automatic start reached the starter")
	}
	for i := range out {
		wantErr(t, "automatic start", out[i].Err, trigger.ErrRunAs)
		if out[i].Job != "" {
			t.Fatal("refusal returned a job")
		}
	}
}

func caseUpstreamRepeat(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b := unit(acme, "a"), unit(acme, "b")

	follower(t, h, "f1", b, a)

	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}

	for range twoFollowers {
		_, err := h.Dispatcher.Upstream(t.Context(), event)
		must(t, "upstream", err)
	}

	if got := rec.Jobs(); len(got) != 0 {
		t.Errorf("two events for one apply started %d jobs, want none", len(got))
	}

	// A second apply is a new event.
	_, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)})
	must(t, "upstream of a second apply", err)

	if got := rec.Jobs(); len(got) != 0 {
		t.Errorf("two applies started %d jobs, want none", len(got))
	}
}

func caseUpstreamNoFollowers(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")

	h.Namespace(t, string(acme))

	out, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)})
	must(t, "upstream", err)

	if len(out) != 0 || len(rec.Starts()) != 0 {
		t.Errorf("outcomes %v and starts %v for a unit that nothing follows", out, rec.Starts())
	}
}

func caseUpstreamMismatch(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b := unit(acme, "a"), unit(acme, "b")

	follower(t, h, "f1", b, a)

	older := h.Doubles.Final(t, a)
	h.Doubles.Final(t, a)
	events := []struct {
		name  string
		event trigger.Applied
	}{
		{"a superseded final version", trigger.Applied{Unit: a, Version: older}},
		{"a version inside a run", trigger.Applied{Unit: a, Version: h.Doubles.Intermediate(t, a)}},
		{"a final version of another unit", trigger.Applied{Unit: a, Version: h.Doubles.Final(t, b)}},
		{"an unknown version", trigger.Applied{Unit: a, Version: "version-unknown"}},
	}

	for i := range events {
		_, err := h.Dispatcher.Upstream(t.Context(), events[i].event)
		wantErr(t, events[i].name, err, trigger.ErrVersionMismatch)
	}

	if len(rec.Starts()) != 0 {
		t.Errorf("a version that is not a final version of the unit started %v", rec.Starts())
	}
}

func caseUpstreamInvalid(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")

	h.Namespace(t, string(acme))

	events := []struct {
		name  string
		event trigger.Applied
	}{
		{"no version", trigger.Applied{Unit: a, Version: ""}},
		{"no unit", trigger.Applied{Unit: noUnit(), Version: "v-1"}},
	}

	for i := range events {
		_, err := h.Dispatcher.Upstream(t.Context(), events[i].event)
		wantErr(t, events[i].name, err, trigger.ErrInvalid)
	}

	if len(rec.Starts()) != 0 {
		t.Errorf("an invalid event started %v", rec.Starts())
	}
}

func caseUpstreamPartial(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b, c := unit(acme, "a"), unit(acme, "b"), unit(acme, "c")

	follower(t, h, "f1", b, a)
	follower(t, h, "f2", c, a)

	rec.FailFor(b, job.ErrLimit)

	out, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)})
	must(t, "upstream", err)

	if len(out) != twoFollowers {
		t.Fatalf("outcomes = %+v, want %d", out, twoFollowers)
	}

	wantErr(t, "outcome of f1", out[0].Err, trigger.ErrRunAs)

	if out[0].Job != "" || !errors.Is(out[1].Err, trigger.ErrRunAs) || out[1].Job != "" {
		t.Errorf("outcomes = %+v, want two refusals", out)
	}
}

func caseScheduled(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	fence := h.Namespace(t, string(acme))

	must(t, "put", h.Store.Put(t.Context(), scheduleTrigger("s1", a), fence, auditOf("trigger:put")))

	slot := nextSlot(t, h, "s1")

	// This schedule trigger names no run-as principal, and no start falls back
	// to a principal that the server makes. So each due slot, also when a second
	// instance fires it, is a refusal with its own audit entry.
	for i, s := range []time.Time{slot, slot.In(time.FixedZone("x", otherZoneOffset)), slot.Add(oneDay)} {
		id, err := h.Dispatcher.Scheduled(t.Context(), acme, "s1", s)
		wantErr(t, "scheduled", err, trigger.ErrRunAs)
		wantErr(t, "scheduled is a denial", err, identity.ErrDenied)
		if id != "" {
			t.Errorf("slot %d started job %q", i, id)
		}
	}

	if len(rec.Starts()) != 0 {
		t.Fatalf("a schedule start reached the starter: %+v", rec.Starts())
	}

	entries := h.Doubles.Refusals(acme)
	if len(entries) != three {
		t.Fatalf("got %d refusals, want %d", len(entries), three)
	}
	for i := range entries {
		checkScheduleRefusal(t, entries[i], "s1")
	}
}

func caseScheduledRefusals(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b := unit(acme, "a"), unit(acme, "b")
	fence := h.Namespace(t, string(acme))

	off := scheduleTrigger("s1", a)
	off.Enabled = false

	must(t, "put off", h.Store.Put(t.Context(), off, fence, auditOf("trigger:put")))
	must(t, "put follows", h.Store.Put(t.Context(), followsTrigger("f1", b, a), fence, auditOf("trigger:put")))
	must(t, "put on", h.Store.Put(t.Context(), scheduleTrigger("s2", a), fence, auditOf("trigger:put")))

	_, err := h.Dispatcher.Scheduled(t.Context(), acme, "s1", at(0))
	wantErr(t, "trigger that is off", err, trigger.ErrDisabled)

	_, err = h.Dispatcher.Scheduled(t.Context(), acme, "nope", at(0))
	wantErr(t, "unknown trigger", err, trigger.ErrNotFound)

	_, err = h.Dispatcher.Scheduled(t.Context(), acme, "f1", at(0))
	wantErr(t, "follows trigger", err, trigger.ErrInvalid)

	_, err = h.Dispatcher.Scheduled(t.Context(), acme, "s2", time.Time{})
	wantErr(t, "zero slot", err, trigger.ErrInvalid)

	// The zero slot is refused before the trigger is read, so an unknown
	// trigger gives ErrInvalid, not ErrNotFound.
	_, err = h.Dispatcher.Scheduled(t.Context(), acme, "unknown-id", time.Time{})
	wantErr(t, "zero slot of an unknown trigger", err, trigger.ErrInvalid)

	slot := nextSlot(t, h, "s2")
	for _, foreign := range []time.Time{slot.Add(time.Minute), slot.Add(time.Nanosecond)} {
		id, slotErr := h.Dispatcher.Scheduled(t.Context(), acme, "s2", foreign)
		wantErr(t, "foreign slot", slotErr, trigger.ErrInvalid)
		if id != "" {
			t.Errorf("foreign slot %v started job %q", foreign, id)
		}
	}

	_, err = h.Dispatcher.Scheduled(t.Context(), other, "s2", at(0))
	wantErr(t, "trigger of another namespace", err, trigger.ErrNotFound)

	if len(rec.Starts()) != 0 {
		t.Errorf("refused fires started %v", rec.Starts())
	}
}

// manual returns a manual request for the trigger id at now.
func manual(id trigger.ID, now time.Time) trigger.ManualRequest {
	return trigger.ManualRequest{
		Namespace: acme, Trigger: id, Now: now, Reason: "test run", Location: noLocation(),
		IdempotencyKey: "", Request: trigger.RequestInfo{Channel: "", SourceIP: "", UserAgent: "", RequestID: ""},
	}
}

func caseManual(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b := unit(acme, "a"), unit(acme, "b")
	fence := h.Namespace(t, string(acme))

	triggers := []trigger.Trigger{scheduleTrigger("s1", a), followsTrigger("f1", b, a), reviewTrigger("r1", a)}
	for i := range triggers {
		must(t, "put", h.Store.Put(t.Context(), triggers[i], fence, auditOf("trigger:put")))
	}

	actor := ActorOf("user:ada")
	now := at(manualMinute)

	for _, id := range []trigger.ID{"s1", "f1", "r1"} {
		_, err := h.Dispatcher.Manual(t.Context(), actor, manual(id, now))
		must(t, "manual "+string(id), err)
	}

	// A double click is one job.
	first, err := h.Dispatcher.Manual(t.Context(), actor, manual("s1", now.Add(doubleClickSpan)))
	must(t, "manual again", err)

	again, err := h.Dispatcher.Manual(t.Context(), actor, manual("s1", now))
	must(t, "manual a third time", err)

	if first != again || len(rec.Jobs()) != len(triggers) {
		t.Errorf("a double click started %d jobs for %d triggers; %q, %q", len(rec.Jobs()), len(triggers), first, again)
	}

	starts := rec.Starts()
	for i := range starts {
		s := &starts[i]

		if s.Actor.Principal.Subject != actor.Principal.Subject || s.Req.Reason == "" ||
			s.Req.IdempotencyKey != trigger.ManualKey(s.Req.Trigger, actor.Principal.Subject, now) {
			t.Errorf("start = %+v, want the actor of the caller and a manual key", *s)
		}
	}
}

func caseManualRefusals(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	fence := h.Namespace(t, string(acme))

	off := scheduleTrigger("s1", a)
	off.Enabled = false

	must(t, "put off", h.Store.Put(t.Context(), off, fence, auditOf("trigger:put")))

	actor := ActorOf("user:ada")

	_, err := h.Dispatcher.Manual(t.Context(), actor, manual("s1", at(0)))
	wantErr(t, "trigger that is off", err, trigger.ErrDisabled)

	_, err = h.Dispatcher.Manual(t.Context(), actor, manual("nope", at(0)))
	wantErr(t, "unknown trigger", err, trigger.ErrNotFound)

	_, err = h.Dispatcher.Manual(t.Context(), actor, manual("", at(0)))
	wantErr(t, "empty ID", err, trigger.ErrInvalid)

	if len(rec.Starts()) != 0 {
		t.Errorf("refused fires started %v", rec.Starts())
	}
}

func caseStartRefused(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	fence := h.Namespace(t, string(acme))

	must(t, "put", h.Store.Put(t.Context(), scheduleTrigger("s1", a), fence, auditOf("trigger:put")))

	for _, refusal := range []error{job.ErrFrozen, job.ErrPolicyDenied, job.ErrUnsupported} {
		rec.FailFor(a, refusal)

		_, err := h.Dispatcher.Manual(t.Context(), ActorOf("user:grace"), manual("s1", at(manualMinute)))
		if !errors.Is(err, refusal) {
			t.Errorf("Manual = %v, want %v", err, refusal)
		}
	}

	if got := rec.Starts(); len(got) != 0 {
		t.Errorf("refused starts were recorded: %v", got)
	}
}

func caseStartActor(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b := unit(acme, "a"), unit(acme, "b")
	fence := h.Namespace(t, string(acme))

	putAll(t, h, fence, scheduleTrigger("s1", a), followsTrigger("f1", b, a), reviewTrigger("r1", a))

	_, err := h.Dispatcher.Scheduled(t.Context(), acme, "s1", nextSlot(t, h, "s1"))
	wantErr(t, "scheduled", err, trigger.ErrRunAs)

	_, err = h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)})
	must(t, "upstream", err)

	caller := ActorOf("user:grace")

	_, err = h.Dispatcher.Manual(t.Context(), caller, manual("r1", at(manualMinute)))
	must(t, "manual", err)

	// The schedule refusal has no actor. The follows refusal names the
	// run-as service principal of the trigger.
	entries := h.Doubles.Refusals(acme)
	if len(entries) != 2 || entries[0].Subject != "system" || entries[1].Subject != followsSubject {
		t.Fatal("wrong automatic actor")
	}
	// Only the manual fire starts a plan, as its caller.
	starts := rec.Starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %+v, want one", starts)
	}

	s := &starts[0]
	p := s.Actor.Principal

	if p.Subject != "user:grace" || s.Req.Source != "" || s.Req.Saver != ada {
		t.Errorf("start = actor %q, source %q, saver %q; want actor user:grace, no source, saver %q",
			p.Subject, s.Req.Source, s.Req.Saver, ada)
	}

	if p.Kind == identity.KindService || p.Admin {
		t.Errorf("start: kind %q, admin %v; want the caller and no admin flag", p.Kind, p.Admin)
	}
}

func caseStartLocation(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b := unit(acme, "a"), unit(acme, "b")
	fence := h.Namespace(t, string(acme))

	putAll(t, h, fence, scheduleTrigger("s1", a), followsTrigger("f1", b, a))

	_, err := h.Dispatcher.Scheduled(t.Context(), acme, "s1", nextSlot(t, h, "s1"))
	wantErr(t, "scheduled", err, trigger.ErrRunAs)

	_, err = h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)})
	must(t, "upstream", err)

	loc := job.Location{Connection: "", Repository: "acme/infra", Ref: "main", Directory: "net", Revision: ""}
	req := manual("s1", at(manualMinute))
	req.Location = loc

	_, err = h.Dispatcher.Manual(t.Context(), ActorOf("user:grace"), req)
	must(t, "manual", err)

	// Only the manual fire starts a plan, and it keeps its location.
	starts := rec.Starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %+v, want one", starts)
	}

	if starts[0].Req.Location != loc {
		t.Errorf("start has the location %+v, want %+v", starts[0].Req.Location, loc)
	}
}

func caseSaverRevoked(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a, b := unit(acme, "a"), unit(acme, "b")
	fence := h.Namespace(t, string(acme))

	putAll(t, h, fence, scheduleTrigger("s1", a), followsTrigger("f1", b, a))

	h.Doubles.RevokeSaver(ada)

	caller := ActorOf("user:grace")

	_, err := h.Dispatcher.Manual(t.Context(), caller, manual("s1", at(manualMinute)))
	wantErr(t, "manual", err, trigger.ErrSaverDenied)

	out, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)})
	must(t, "upstream", err)

	if len(out) != 1 || out[0].Job != "" {
		t.Fatalf("upstream outcomes = %+v, want one outcome and no job", out)
	}

	wantErr(t, "upstream outcome", out[0].Err, trigger.ErrRunAs)

	if got := rec.Starts(); len(got) != 0 {
		t.Errorf("a saver that lost access started %v", got)
	}

	refusals := h.Doubles.Refusals(acme)
	subjects := []string{"user:grace", followsSubject}
	if len(refusals) != len(subjects) {
		t.Fatalf("audit entries of refusals = %d, want %d", len(refusals), len(subjects))
	}

	for i := range refusals {
		e := &refusals[i]
		changes := map[string]string{}

		for _, ch := range e.Changes {
			changes[ch.Key] = ch.New
		}

		if e.Outcome != audit.OutcomeDenied || e.Subject != subjects[i] ||
			e.Action != string(identity.ActionUnitRunPlan) ||
			changes["trigger-saver"] != []string{ada, ""}[i] ||
			changes["trigger"] == "" {
			t.Errorf(
				"refusal %d = %+v, want a denied start by %q with the expected trigger details",
				i,
				*e,
				subjects[i],
			)
		}
	}

	// The check reads the access of the saver at each start.
	h.Doubles.RestoreSaver(ada)

	_, err = h.Dispatcher.Manual(t.Context(), caller, manual("s1", at(manualMinute+1)))
	must(t, "manual after the access came back", err)
}

func caseSaverReplaced(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	fence := h.Namespace(t, string(acme))

	tr := scheduleTrigger("s1", a)
	must(t, "put", h.Store.Put(t.Context(), tr, fence, auditOf("trigger:put")))

	tr.LastSaver, tr.LastSaverID = grace, SaverIDOf(grace)
	must(t, "replace", h.Store.Put(t.Context(), tr, fence, auditOf("trigger:put")))

	h.Doubles.RevokeSaver(ada)

	caller := ActorOf("user:ada")

	_, err := h.Dispatcher.Manual(t.Context(), caller, manual("s1", at(manualMinute)))
	must(t, "manual with the first saver revoked", err)

	h.Doubles.RevokeSaver(grace)

	_, err = h.Dispatcher.Manual(t.Context(), caller, manual("s1", at(manualMinute+1)))
	wantErr(t, "manual with the last saver revoked", err, trigger.ErrSaverDenied)

	if got := rec.Jobs(); len(got) != 1 {
		t.Errorf("started %d jobs, want 1", len(got))
	}
}

// caseInvalidRow stores rows that Validate refuses, as a row of another version
// would be, and fires each. The dispatcher must fail closed.
func caseInvalidRow(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	if h.StoreRaw == nil {
		t.Skip("the harness has no raw store hook")
	}

	a, b := unit(acme, "a"), unit(acme, "b")

	h.Namespace(t, string(acme))

	badSchedule := withFrequency(scheduleTrigger("s1", a), cronOf("* * * * *"), true)
	badFollows := followsTrigger("f1", b, unit(other, "a"))

	h.StoreRaw(t, badSchedule)
	h.StoreRaw(t, badFollows)

	_, err := h.Dispatcher.Scheduled(t.Context(), acme, "s1", at(0))
	wantErr(t, "scheduled", err, trigger.ErrInvalid)

	_, err = h.Dispatcher.Manual(t.Context(), ActorOf("user:ada"), manual("s1", at(0)))
	wantErr(t, "manual of a schedule trigger", err, trigger.ErrInvalid)

	_, err = h.Dispatcher.Manual(t.Context(), ActorOf("user:ada"), manual("f1", at(0)))
	wantErr(t, "manual of a follows trigger", err, trigger.ErrInvalid)

	// This row is a follower of a by its source, so Upstream finds it. Its
	// outcome carries the refusal, and no plan starts.
	withFreq := followsTrigger("f2", b, a)
	withFreq.Frequency = trigger.Frequency{Preset: cron.PresetDaily, Cron: ""}
	h.StoreRaw(t, withFreq)

	out, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)})
	must(t, "upstream", err)

	if len(out) != 1 || out[0].Job != "" {
		t.Fatalf("outcomes = %+v, want one outcome and no job", out)
	}

	wantErr(t, "upstream outcome", out[0].Err, trigger.ErrInvalid)

	if len(rec.Starts()) != 0 {
		t.Errorf("rows that do not validate started %v", rec.Starts())
	}
}

// wantKeylessJobs is the count of jobs that caseManualKey expects: one for the
// first key, one for the second key, and one for each of two minutes with no key.
const wantKeylessJobs = 4

func caseManualKey(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	fence := h.Namespace(t, string(acme))

	must(t, "put", h.Store.Put(t.Context(), scheduleTrigger("s1", a), fence, auditOf("trigger:put")))

	actor := ActorOf("user:ada")

	keyed := manual("s1", at(manualMinute))
	keyed.IdempotencyKey = "click-1"

	first, err := h.Dispatcher.Manual(t.Context(), actor, keyed)
	must(t, "manual with a key", err)

	// The retry comes in the next minute, and the key still gives the same job.
	keyed.Now = at(manualMinute + 1)

	again, err := h.Dispatcher.Manual(t.Context(), actor, keyed)
	must(t, "manual with the key again", err)

	if first != again || len(rec.Jobs()) != 1 {
		t.Errorf("one key gave %d jobs; %q, %q; want 1", len(rec.Jobs()), first, again)
	}

	if got := rec.Starts()[0].Req.IdempotencyKey; got != "click-1" {
		t.Errorf("key of the start = %q, want the key of the caller", got)
	}

	// Another key is another job.
	keyed.IdempotencyKey = "click-2"

	other, err := h.Dispatcher.Manual(t.Context(), actor, keyed)
	must(t, "manual with another key", err)

	if other == first || len(rec.Jobs()) != 2 {
		t.Errorf("another key gave %d jobs, job %q; want 2", len(rec.Jobs()), other)
	}

	// With no key, the key holds the minute: a fire in the next minute is a
	// new job.
	for _, minute := range []int{manualMinute + 2, manualMinute + 3} {
		_, err = h.Dispatcher.Manual(t.Context(), actor, manual("s1", at(minute)))
		must(t, "manual with no key", err)
	}

	if got := len(rec.Jobs()); got != wantKeylessJobs {
		t.Errorf("fires with no key in two minutes made %d jobs in all, want %d", got, wantKeylessJobs)
	}
}

func caseManualRequest(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	fence := h.Namespace(t, string(acme))

	must(t, "put", h.Store.Put(t.Context(), scheduleTrigger("s1", a), fence, auditOf("trigger:put")))

	req := manual("s1", at(manualMinute))
	req.Request = trigger.RequestInfo{
		Channel: audit.ChannelAPI, SourceIP: "192.0.2.7", UserAgent: "test-agent", RequestID: "req-1",
	}

	_, err := h.Dispatcher.Manual(t.Context(), ActorOf("user:ada"), req)
	must(t, "manual", err)

	starts := rec.Starts()
	if len(starts) != 1 || starts[0].Req.Request != req.Request {
		t.Fatalf("starts = %+v, want one start with the request %+v", starts, req.Request)
	}

	// A start that no person makes does not reach the starter.
	_, err = h.Dispatcher.Scheduled(t.Context(), acme, "s1", nextSlot(t, h, "s1"))
	wantErr(t, "scheduled", err, trigger.ErrRunAs)

	if got := len(rec.Starts()); got != 1 {
		t.Errorf("starts = %d, want only the manual fire", got)
	}
}

func caseSaverReused(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	fence := h.Namespace(t, string(acme))

	must(t, "put", h.Store.Put(t.Context(), scheduleTrigger("s1", a), fence, auditOf("trigger:put")))

	// The principal ada is deleted, and a new principal takes the subject.
	h.Doubles.ReuseSubject(ada)

	_, err := h.Dispatcher.Manual(t.Context(), ActorOf(ada), manual("s1", at(manualMinute)))
	wantErr(t, "manual with a reused subject", err, trigger.ErrSaverDenied)

	if got := rec.Jobs(); len(got) != 0 {
		t.Errorf("started %d jobs, want none", len(got))
	}
}

func caseNewFinalBeforeStart(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	checkNewFinal(t, h, rec, "f1", 0)
}

func caseNewFinalDuringFanout(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()
	checkNewFinal(t, h, rec, "f2", 1)
}

func checkNewFinal(t *testing.T, h Harness, rec *Recorder, advanceAt trigger.ID, want int) {
	t.Helper()
	a := unit(acme, "a")
	follower(t, h, "f1", unit(acme, "b"), a)
	follower(t, h, "f2", unit(acme, "c"), a)
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}
	// Commit the newer version while this event is in progress. This puts
	// the write after follower lookup and before StartPlan without a sleep.
	h.Doubles.duringCheck = func(id trigger.ID) {
		if id == advanceAt {
			h.Doubles.Final(t, a)
		}
	}
	out, err := h.Dispatcher.Upstream(t.Context(), event)
	wantErr(t, "superseded event", err, trigger.ErrVersionMismatch)
	if len(rec.Starts()) != 0 {
		t.Fatal("unexpected automatic start")
	}
	if !slices.Equal(idsOf(out), []trigger.ID{"f1", "f2"}) {
		t.Fatalf("outcomes = %+v, want f1 and f2 in order", out)
	}
	if want != 0 && (len(out) == 0 || out[0].Job != "" || !errors.Is(out[0].Err, trigger.ErrRunAs)) {
		t.Fatalf("lost the earlier refusal: %+v", out)
	}
	for i := want; i < len(out); i++ {
		if out[i].Job != "" || !errors.Is(out[i].Err, trigger.ErrVersionMismatch) {
			t.Errorf("outcome %d = %+v, want no job and %v", i, out[i], trigger.ErrVersionMismatch)
		}
	}
}

// errVersionsDown is the error of a store of state versions that is down.
var errVersionsDown = errors.New("the store of state versions is down")

func caseUpstreamMismatchNoFollowers(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	h.Namespace(t, string(acme))

	older := h.Doubles.Final(t, a)
	h.Doubles.Final(t, a)

	// No follower runs the check of start, so only the check before the
	// follower lookup refuses these events.
	for _, version := range []string{older, h.Doubles.Intermediate(t, a), "version-unknown"} {
		out, err := h.Dispatcher.Upstream(t.Context(), trigger.Applied{Unit: a, Version: version})
		wantErr(t, "upstream of "+version, err, trigger.ErrVersionMismatch)

		if len(out) != 0 {
			t.Errorf("outcomes of %s = %+v, want none", version, out)
		}
	}

	if len(rec.Starts()) != 0 {
		t.Errorf("starts = %+v, want none", rec.Starts())
	}
}

func caseUpstreamReadFails(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	follower(t, h, "f1", unit(acme, "b"), a)
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}

	h.Doubles.versionsErr = func(_ graph.Unit, _ int) error { return errVersionsDown }

	out, err := h.Dispatcher.Upstream(t.Context(), event)
	wantErr(t, "upstream with no state versions", err, errVersionsDown)

	if len(out) != 0 || len(rec.Starts()) != 0 {
		t.Errorf("outcomes %+v and starts %+v, want none", out, rec.Starts())
	}
}

func caseRecheckReadFails(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	a := unit(acme, "a")
	follower(t, h, "f1", unit(acme, "b"), a)
	follower(t, h, "f2", unit(acme, "c"), a)
	event := trigger.Applied{Unit: a, Version: h.Doubles.Final(t, a)}

	// The first read, before the follower lookup, succeeds. The read before
	// the first start fails.
	const firstRecheck = 2

	h.Doubles.versionsErr = func(_ graph.Unit, n int) error {
		if n >= firstRecheck {
			return errVersionsDown
		}

		return nil
	}

	out, err := h.Dispatcher.Upstream(t.Context(), event)
	wantErr(t, "upstream with a failed read before the start", err, errVersionsDown)

	if len(rec.Starts()) != 0 {
		t.Errorf("starts = %+v, want none", rec.Starts())
	}

	if !slices.Equal(idsOf(out), []trigger.ID{"f1", "f2"}) {
		t.Fatalf("outcomes = %+v, want f1 and f2 in order", out)
	}

	for i := range out {
		if out[i].Job != "" || !errors.Is(out[i].Err, errVersionsDown) {
			t.Errorf("outcome %d = %+v, want no job and %v", i, out[i], errVersionsDown)
		}
	}
}

const lastFollower = "last"

func caseManualDeepChain(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	const limit = 10
	source := unit(acme, "root-canary")
	for i := range limit {
		next := unit(acme, fmt.Sprintf("ancestor-%d", i))
		follower(t, h, trigger.ID("follow-"+next.ID), next, source)
		source = next
	}

	follower(t, h, lastFollower, unit(acme, "target"), source)
	checkFireModes(t, h, rec, source)
}

func caseManualRestoredCycle(t *testing.T, h Harness, rec *Recorder) {
	t.Helper()

	if h.StoreRaw == nil {
		t.Skip("no raw trigger insert")
	}

	source := unit(acme, "source")
	follower(t, h, lastFollower, unit(acme, "target"), source)
	h.StoreRaw(t, followsTrigger("back-canary", source, unit(acme, "target")))
	checkFireModes(t, h, rec, source)
}

// The current run-as refusal must precede any depth decision. Only the
// caller's manual fire can reach the starter, even for the same trigger.
func checkFireModes(t *testing.T, h Harness, rec *Recorder, source graph.Unit) {
	t.Helper()

	checkAutomaticDenial(t, h, rec, source)

	caller := ActorOf(grace)
	now := at(manualMinute)
	id, err := h.Dispatcher.Manual(t.Context(), caller, manual(lastFollower, now))
	must(t, "manual", err)
	starts := rec.Starts()
	if id == "" || rec.startCalls() != 1 || len(starts) != 1 ||
		starts[0].Job != id || starts[0].Unit != unit(acme, "target") {
		t.Fatal("want one manual plan on the target")
	}

	checkManualOrigin(t, &starts[0])
	if len(h.Doubles.Refusals(acme)) != 1 {
		t.Fatal("manual fire added a refusal")
	}
}

func checkManualOrigin(t *testing.T, s *Start) {
	t.Helper()

	if s.Actor.Principal.Subject != grace || s.Req.Source != "" || s.Req.Saver != ada ||
		s.Req.Kind != trigger.KindFollows || s.Req.Trigger != lastFollower ||
		s.Req.IdempotencyKey != trigger.ManualKey(lastFollower, grace, at(manualMinute)) {
		t.Fatal("manual plan lost the caller, trigger, saver or manual key")
	}
}

func checkAutomaticDenial(t *testing.T, h Harness, rec *Recorder, source graph.Unit) {
	t.Helper()

	event := trigger.Applied{Unit: source, Version: h.Doubles.Final(t, source)}
	out, err := h.Dispatcher.Upstream(t.Context(), event)
	must(t, "upstream", err)
	if len(out) != 1 || out[0].Trigger != lastFollower || out[0].Job != "" || rec.startCalls() != 0 {
		t.Fatal("want only the last follower and no automatic start")
	}
	wantErr(t, "automatic", out[0].Err, trigger.ErrRunAs)
	if out[0].Err == nil || out[0].Err.Error() != trigger.ErrRunAs.Error() {
		t.Fatal("automatic refusal disclosed extra detail")
	}

	entries := h.Doubles.Refusals(acme)
	if len(entries) != 1 {
		t.Fatal("want exactly one automatic refusal")
	}
	checkAuditEntries(t, entries, []string{"target"}, event.Version, []trigger.ID{lastFollower})
}
