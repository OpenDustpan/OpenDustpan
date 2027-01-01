package trigger_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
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
		name       string
		saverErr   error
		wantAudit  int
		wantDenied bool
		wantReason string
	}{
		{
			"a saver that lost access, with a failing audit store", trigger.ErrSaverDenied, 1, true,
			"the last saver of the trigger no longer holds the actions of a start",
		},
		{
			"a saver classified as a service principal", trigger.ErrSaverClassified, 1, true,
			"a classification made the last saver of the trigger a service principal",
		},
		{"a port that fails writes no denial entry", errGrantDown, 0, false, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newDispatcherRig(t, nil)
			r.savers.err = tt.saverErr

			_, err := r.d.Manual(t.Context(), triggertest.ActorOf("user:grace"), trigger.ManualRequest{
				Namespace:      acme,
				Trigger:        "s1",
				Now:            time.UnixMilli(1_800_000_000_000),
				Reason:         "test run",
				IdempotencyKey: "",
				Location:       job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
				Request:        trigger.RequestInfo{Channel: "", SourceIP: "", UserAgent: "", RequestID: ""},
			})
			if err == nil {
				t.Fatal("Manual = nil, want a refusal")
			}

			if errors.Is(err, trigger.ErrSaverDenied) != tt.wantDenied {
				t.Errorf("Manual = %v, want denied %v", err, tt.wantDenied)
			}

			if r.audit.calls != tt.wantAudit || r.starter.started != 0 {
				t.Fatalf("audit calls %d, starts %d; want %d and 0", r.audit.calls, r.starter.started, tt.wantAudit)
			}
			if tt.wantReason != "" && r.audit.entries[0].Reason != tt.wantReason {
				t.Errorf("want one audit entry with reason %q", tt.wantReason)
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
	wantErr(t, "Upstream", err, errAuditDown)
	wantErr(t, "Upstream", err, trigger.ErrRunAs)
	if len(out) != 1 || !errors.Is(out[0].Err, trigger.ErrRunAs) || out[0].Job != "" ||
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
	wantErr(t, "Upstream", err, errAuditDown)
	wantErr(t, "Upstream", err, trigger.ErrRunAs)
	if errors.Is(err, trigger.ErrInvalid) {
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
		"wrong ID", "foreign", "person", "builtin", "disabled", "broken", "failed read", "gone", "missing", "off",
		"unwired", "valid",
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
	store.triggers[row.ID] = row
	if !row.Enabled {
		store.stray = []trigger.Trigger{row}
	}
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
	wantErr(t, "Upstream", err, errAuditDown)
	wantErr(t, "Upstream", err, trigger.ErrRunAs)
	if len(out) != 1 || out[0].Job != "" || !errors.Is(out[0].Err, trigger.ErrRunAs) ||
		!errors.Is(out[0].Err, errAuditDown) ||
		errors.Is(out[0].Err, errGrantDown) ||
		log.calls != 1 ||
		starter.started != 0 {
		t.Fatal("want one closed refusal even when audit fails")
	}
	checkActorReadError(t, mode, out[0].Err)
	checkRefusalEntry(t, mode, records, log.entries[0])
}

func checkActorReadError(t *testing.T, mode string, err error) {
	t.Helper()
	if errors.Is(err, job.ErrCheckUnavailable) != (mode == "failed read") {
		t.Error("only a failed principal read should report an unavailable check")
	}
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

	slot, err := trigger.NextSlot(r.store.triggers["s1"], time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.d.Scheduled(t.Context(), acme, "s1", slot)
	if !errors.Is(err, trigger.ErrRunAs) || r.audit.calls != 1 ||
		r.audit.entries[0].Reason != "trigger.run-as-denied" || r.audit.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("Scheduled = %v with %d audit calls; want one run-as denial", err, r.audit.calls)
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
	case "gone", "failed read":
		r.err = map[string]error{"gone": principal.ErrNotFound, "failed read": errGrantDown}[mode]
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

// TestDispatcherScheduleStartFailsClosed proves that a due schedule slot never
// starts a plan as a principal that the server makes. The trigger has no
// run-as principal, so the start is refused with ErrRunAs, and the refusal
// writes one audit entry with the reason trigger.run-as-denied.
func TestDispatcherScheduleStartFailsClosed(t *testing.T) {
	t.Parallel()

	r := newDispatcherRig(t, nil)

	slot, err := trigger.NextSlot(r.store.triggers["s1"], time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatal(err)
	}

	id, err := r.d.Scheduled(t.Context(), acme, "s1", slot)
	wantErr(t, "Scheduled", err, trigger.ErrRunAs)

	if id != "" || r.starter.started != 0 {
		t.Errorf("Scheduled started job %q, %d starts; want none", id, r.starter.started)
	}

	// The audit store of the rig is down, so the error holds both causes and
	// the start still does not take place.
	wantErr(t, "Scheduled with a failing audit store", err, errAuditDown)

	if r.audit.calls != 1 {
		t.Fatalf("audit calls %d, want 1", r.audit.calls)
	}

	e := r.audit.entries[0]
	if e.Reason != "trigger.run-as-denied" || e.Outcome != audit.OutcomeDenied || e.Subject != "system" {
		t.Errorf("audit entry %+v; want one denied run-as entry by no principal", e)
	}
}
