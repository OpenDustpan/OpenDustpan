package trigger_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

type countingStarter struct {
	started int
	// err is the refusal of the job service. Nil starts the plan.
	err error
}

func newStarter() *countingStarter { return &countingStarter{started: 0, err: nil} }

func (s *countingStarter) StartPlan(context.Context, job.Actor, graph.Unit, trigger.PlanRequest) (job.ID, error) {
	if s.err != nil {
		return "", s.err
	}
	s.started++

	return "job-1", nil
}

type failingAudit struct {
	calls   int
	entries []audit.Entry
}

func newAudit() *failingAudit { return &failingAudit{calls: 0, entries: nil} }

// errAuditDown is the error of an audit store that is down.
var errAuditDown = errors.New("audit store is down")

// errGrantDown is the error of a grant store that is down.
var errGrantDown = errors.New("grant store is down")

func (a *failingAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.calls++
	a.entries = append(a.entries, e)

	return audit.Entry{}, errAuditDown
}

type dispatcherRig struct {
	d       trigger.Dispatcher
	starter *countingStarter
	audit   *failingAudit
	savers  *fakeSaverCheck
	store   *fakeStore
}

func newDispatcherRig(t *testing.T, versions trigger.Versions) *dispatcherRig {
	t.Helper()

	r := &dispatcherRig{
		d:       nil,
		starter: newStarter(), audit: newAudit(), savers: newSaverCheck(), store: newStore(),
	}

	d, err := trigger.NewDispatcher(trigger.DispatcherConfig{
		Follows: triggertest.NewDoubles(),
		Store:   r.store, Starter: r.starter, Savers: r.savers, Units: newUnits(), Audit: r.audit,
		Fences: newFences(), Versions: versions, Now: func() time.Time { return time.UnixMilli(1_800_000_000_000) },
	})
	if err != nil {
		t.Fatalf("NewDispatcher = %v", err)
	}

	r.d = d
	r.store.triggers["s1"] = schedule("s1", trigger.Frequency{Preset: "daily", Cron: ""})

	return r
}

func TestNewDispatcherNeedsPorts(t *testing.T) {
	t.Parallel()

	full := trigger.DispatcherConfig{
		Follows: triggertest.NewDoubles(),
		Store:   newStore(), Starter: newStarter(), Savers: newSaverCheck(), Units: newUnits(),
		Audit: newAudit(), Fences: newFences(), Versions: nil, Now: nil,
	}

	for name, mutate := range map[string]func(*trigger.DispatcherConfig){
		"no store":   func(c *trigger.DispatcherConfig) { c.Store = nil },
		"no starter": func(c *trigger.DispatcherConfig) { c.Starter = nil },
		"no savers":  func(c *trigger.DispatcherConfig) { c.Savers = nil },
		"no units":   func(c *trigger.DispatcherConfig) { c.Units = nil },
		"no audit":   func(c *trigger.DispatcherConfig) { c.Audit = nil },
		"no fences":  func(c *trigger.DispatcherConfig) { c.Fences = nil },
	} {
		cfg := full
		mutate(&cfg)

		if _, err := trigger.NewDispatcher(cfg); !errors.Is(err, trigger.ErrInvalid) {
			t.Errorf("%s: NewDispatcher = %v, want ErrInvalid", name, err)
		}
	}

	if _, err := trigger.NewDispatcher(full); err != nil {
		t.Errorf("a dispatcher with no versions and no clock: NewDispatcher = %v", err)
	}
}

func TestDispatcherUpstreamWithoutVersionsFailsClosed(t *testing.T) {
	t.Parallel()

	r := newDispatcherRig(t, nil)

	_, err := r.d.Upstream(t.Context(), trigger.Applied{Unit: unit("a"), Version: "v-1"})
	wantErr(t, "Upstream", err, trigger.ErrVersionMismatch)

	if r.starter.started != 0 {
		t.Errorf("started %d plans, want none", r.starter.started)
	}
}

func TestDispatcherRefusalIsAuditedAndFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		saverErr    error
		wantAudit   int
		wantDenied  bool
		wantAuditIn bool
	}{
		{"a saver that lost access, with a failing audit store", trigger.ErrSaverDenied, 1, true, true},
		{"a port that fails writes no denial entry", errGrantDown, 0, false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newDispatcherRig(t, nil)
			r.savers.err = tt.saverErr

			_, err := r.d.Manual(t.Context(), personActor("user:grace"), manualOf("s1"))
			if err == nil {
				t.Fatal("Manual = nil, want a refusal")
			}

			if errors.Is(err, trigger.ErrSaverDenied) != tt.wantDenied {
				t.Errorf("Manual = %v, want denied %v", err, tt.wantDenied)
			}

			if r.audit.calls != tt.wantAudit || r.starter.started != 0 {
				t.Errorf("audit calls %d, starts %d; want %d and 0", r.audit.calls, r.starter.started, tt.wantAudit)
			}
		})
	}
}

type onlyVersion struct{ id string }

func (v onlyVersion) LastFinal(context.Context, graph.Unit) (string, bool, error) {
	return v.id, v.id != "", nil
}

func TestDispatcherUpstreamUsesTheLastFinalVersion(t *testing.T) {
	t.Parallel()

	r := newDispatcherRig(t, onlyVersion{id: "v-2"})
	row := follows("f1", "b", "a")
	row.RunAsID = "prn-ci"
	r.store.triggers["f1"] = row

	// An event for an older version starts nothing, and so does an unknown one.
	for _, version := range []string{"v-1", "v-3"} {
		_, err := r.d.Upstream(t.Context(), trigger.Applied{Unit: unit("a"), Version: version})
		wantErr(t, "Upstream "+version, err, trigger.ErrVersionMismatch)
	}

	out, err := r.d.Upstream(t.Context(), trigger.Applied{Unit: unit("a"), Version: "v-2"})
	if err != nil || len(out) != 1 || !errors.Is(out[0].Err, trigger.ErrRunAs) || out[0].Job != "" ||
		r.starter.started != 0 {
		t.Errorf("Upstream = %+v, %v; want one denied plan", out, err)
	}
}

func TestDispatcherUpstreamRefusesAFollowerOfAnotherSource(t *testing.T) {
	t.Parallel()

	r := newDispatcherRig(t, onlyVersion{id: "v-2"})
	row := follows("f1", "b", "a")
	row.RunAsID = "prn-ci"
	r.store.triggers["f1"] = row
	// A faulty store returns a row that follows another unit. It gets its own
	// refusal, and the next follower gets its own check.
	r.store.stray = []trigger.Trigger{follows("f0", "c", "x")}

	out, err := r.d.Upstream(t.Context(), trigger.Applied{Unit: unit("a"), Version: "v-2"})
	if err != nil {
		t.Fatalf("Upstream = %v", err)
	}

	if len(out) != 2 || out[0].Trigger != "f0" || out[0].Job != "" || !errors.Is(out[0].Err, trigger.ErrInvalid) ||
		out[1].Trigger != "f1" || out[1].Job != "" || !errors.Is(out[1].Err, trigger.ErrRunAs) {
		t.Errorf("outcomes = %+v, want a refusal of f0 and a run-as refusal of f1", out)
	}

	if r.starter.started != 0 {
		t.Errorf("started %d plans, want none", r.starter.started)
	}
}

func TestDispatcherUpstreamRefusesARowOfAnotherKind(t *testing.T) {
	t.Parallel()

	r := newDispatcherRig(t, onlyVersion{id: "v-2"})
	// A faulty store returns a schedule row with the source of the event. A
	// start of it would not get the run-as check of a follows plan.
	other := schedule("s0", trigger.Frequency{Preset: "daily", Cron: ""})
	other.Unit = unit("c")
	other.Source = unit("a")
	r.store.stray = []trigger.Trigger{other}

	out, err := r.d.Upstream(t.Context(), trigger.Applied{Unit: unit("a"), Version: "v-2"})
	if err != nil || len(out) != 1 || out[0].Trigger != "s0" || out[0].Job != "" ||
		!errors.Is(out[0].Err, trigger.ErrInvalid) || r.starter.started != 0 || r.audit.calls != 0 {
		t.Errorf("Upstream = %+v, %v; want one refusal of s0 and no start", out, err)
	}
}

type followsRecord struct {
	p     principal.Principal
	err   error
	calls int
}

func (r *followsRecord) GetPrincipal(context.Context, string) (principal.Principal, error) {
	r.calls++
	return r.p, r.err
}

func TestFollowsActorRefusal(t *testing.T) {
	t.Parallel()
	modes := []string{
		"wrong ID", "foreign", "person", "builtin", "disabled", "broken", "failed read", "missing", "off", "unwired",
		"valid",
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			p, err := triggertest.NewDoubles().GetPrincipal(t.Context(), "prn-ci")
			if err != nil {
				t.Fatal(err)
			}
			records := &followsRecord{p: p, err: nil, calls: 0}
			row := follows("f1", "b", "a")
			row.RunAsID = p.ID
			wantReads := records.damage(mode, &row)
			checkActorRefusal(t, mode, row, records)
			if records.calls != wantReads {
				t.Fatalf("principal lookups = %d, want %d", records.calls, wantReads)
			}
		})
	}
}

func checkActorRefusal(t *testing.T, mode string, row trigger.Trigger, records *followsRecord) {
	t.Helper()
	store, starter, log := newStore(), newStarter(), newAudit()
	store.stray = []trigger.Trigger{row}
	cfg := trigger.DispatcherConfig{
		Follows:  records,
		Store:    store,
		Starter:  starter,
		Savers:   newSaverCheck(),
		Units:    newUnits(),
		Audit:    log,
		Fences:   newFences(),
		Versions: onlyVersion{id: "v-2"},
		Now:      func() time.Time { return time.UnixMilli(1800000000000) },
	}
	if mode == "unwired" {
		cfg.Follows = nil
	}
	d, err := trigger.NewDispatcher(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.Upstream(t.Context(), trigger.Applied{Unit: row.Source, Version: "v-2"})
	if err != nil || len(out) != 1 || out[0].Job != "" || !errors.Is(out[0].Err, trigger.ErrRunAs) ||
		!errors.Is(out[0].Err, errAuditDown) ||
		errors.Is(out[0].Err, errGrantDown) ||
		log.calls != 1 ||
		starter.started != 0 {
		t.Fatal("want one closed refusal even when audit fails")
	}
	checkRefusalEntry(t, mode, records, log.entries[0])
}

// checkRefusalEntry checks that the entry names the service only when the
// lookup accepted it. A rejected record must not appear in the entry, and the
// namespace service principal never stands in for it.
func checkRefusalEntry(t *testing.T, mode string, records *followsRecord, e audit.Entry) {
	t.Helper()
	wantSubject, wantKind := "system", ""
	if mode == "valid" {
		wantSubject, wantKind = records.p.Subject, "service"
	}
	if e.Subject != wantSubject || e.PrincipalKind != wantKind || e.Reason != "trigger.run-as-denied" ||
		e.Outcome != audit.OutcomeDenied || len(e.Changes) != 1 {
		t.Fatalf("entry = subject %q, kind %q, reason %q, outcome %q, %d changes; want %q, %q",
			e.Subject, e.PrincipalKind, e.Reason, e.Outcome, len(e.Changes), wantSubject, wantKind)
	}
}

func TestDispatcherAuditsARunAsRefusalOfTheStarter(t *testing.T) {
	t.Parallel()

	r := newDispatcherRig(t, nil)
	r.starter.err = fmt.Errorf("start plan: %w", trigger.ErrRunAs)

	_, err := r.d.Manual(t.Context(), personActor("user:grace"), manualOf("s1"))
	if !errors.Is(err, trigger.ErrRunAs) || r.audit.calls != 1 ||
		r.audit.entries[0].Reason != "trigger.run-as-denied" || r.audit.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("Manual = %v with %d audit calls; want one run-as denial", err, r.audit.calls)
	}
}

// personActor returns the actor of a person with the subject subject.
func personActor(subject string) job.Actor {
	var a job.Actor
	a.Principal.Subject = subject

	return a
}

// manualOf returns a manual request for the trigger id of acme.
func manualOf(id trigger.ID) trigger.ManualRequest {
	return trigger.ManualRequest{
		Namespace: acme, Trigger: id, Now: time.UnixMilli(1_800_000_000_000), Reason: "test run",
		Location: noLocation(), IdempotencyKey: "",
		Request: trigger.RequestInfo{Channel: "", SourceIP: "", UserAgent: "", RequestID: ""},
	}
}

func (r *followsRecord) damage(mode string, row *trigger.Trigger) int {
	wantReads := 1
	switch mode {
	case "wrong ID":
		r.p.ID = "prn-other"
	case "foreign":
		r.p.Namespace = "other"
	case "person":
		r.p.Kind = principal.KindPerson
	case "builtin":
		r.p.Source = principal.SourceBuiltin
	case "valid":
	case "disabled":
		r.p.DisabledAt = r.p.CreatedAt
	case "broken":
		r.p.Subject = "bad\ncanary"
	case "failed read":
		r.err = errGrantDown
	case "missing":
		row.RunAsID = ""
		wantReads = 0
	case "off":
		row.Enabled = false
		wantReads = 0
	default:
		wantReads = 0
	}
	return wantReads
}

// TestDispatcherScheduledFailsClosed sends a due schedule slot straight to the
// dispatcher. A schedule trigger has no run-as principal, so the slot gets
// ErrRunAs and one denied entry, even with a saver that holds its access and a
// starter that would accept the plan. The entry names no service identity of
// the namespace.
func TestDispatcherScheduledFailsClosed(t *testing.T) {
	t.Parallel()

	r := newDispatcherRig(t, nil)

	id, err := r.d.Scheduled(t.Context(), acme, "s1", firstSlot(t, r))
	checkNoStart(t, r, id, err)

	// The audit store is down: the refusal holds and names both causes.
	if !errors.Is(err, trigger.ErrRunAs) || !errors.Is(err, errAuditDown) || r.audit.calls != 1 {
		t.Fatalf("Scheduled = %v with %d audit calls, want one run-as entry", err, r.audit.calls)
	}

	e := r.audit.entries[0]
	if e.Subject != "system" || e.Subject == identity.NamespaceServiceSubject(acme) || e.PrincipalKind != "" ||
		e.Reason != "trigger.run-as-denied" || e.Outcome != audit.OutcomeDenied || len(e.Changes) != 1 {
		t.Errorf("entry = %+v, want one run-as denial by the system", e)
	}
}

// TestDispatcherScheduledRefusesADamagedRow stores schedule rows that the row
// checks refuse. The refusal comes before the actor, so the row gets no start
// and no entry with a principal from it.
func TestDispatcherScheduledRefusesADamagedRow(t *testing.T) {
	t.Parallel()

	tests := map[string]func(*trigger.Trigger){
		"a run-as value": func(row *trigger.Trigger) { row.RunAsID = "prn-ci" },
		"a source unit":  func(row *trigger.Trigger) { row.Source = unit("a") },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newDispatcherRig(t, nil)
			slot := firstSlot(t, r)
			row := r.store.triggers["s1"]
			mutate(&row)
			r.store.triggers["s1"] = row

			id, err := r.d.Scheduled(t.Context(), acme, "s1", slot)
			checkNoStart(t, r, id, err)

			if r.audit.calls != 0 || errors.Is(err, errAuditDown) {
				t.Errorf("Scheduled = %v with %d audit calls, want a row refusal", err, r.audit.calls)
			}
		})
	}
}

// firstSlot returns the first slot of the schedule s1 of the rig.
func firstSlot(t *testing.T, r *dispatcherRig) time.Time {
	t.Helper()

	slot, err := trigger.NextSlot(r.store.triggers["s1"], time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatal(err)
	}

	return slot
}

// checkNoStart checks that a refused start reached no saver check and no
// starter.
func checkNoStart(t *testing.T, r *dispatcherRig, id job.ID, err error) {
	t.Helper()

	if id != "" || err == nil || r.starter.started != 0 || r.savers.started != 0 {
		t.Fatalf("Scheduled = %q, %v, %d starts, %d saver checks; want a refusal and no check",
			id, err, r.starter.started, r.savers.started)
	}
}
