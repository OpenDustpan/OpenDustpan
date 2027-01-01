package jobtest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// NoGates is the job.GateGuard of a test harness whose units no enforced gate
// covers: it returns an empty list for every unit. The cases of the gates at
// the claim build their own claimer with a guard that they control. A server
// uses the guard over its gate store.
type NoGates struct{}

// Enforced implements job.GateGuard. It finds no gate.
func (NoGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	return []job.EnforcedGate{}, nil
}

// MissingParts implements job.GateGuard. No part is missing.
func (NoGates) MissingParts() error { return nil }

// claimGateCases returns the cases of the gates at the claim: each claim meets
// the enforced gates of its unit again, so a gate saved after the start stops
// the phase.
func claimGateCases() []suiteCase {
	return []suiteCase{
		{"claim hold: a freeze or a lock after the dispatch sends the phase back to its queue", testClaimHeld},
		{"claim hold: a plan phase and a break-glass pass", testClaimHoldPasses},
		{"claim hold: a takeover waits, and one after a change fails", testClaimHoldTakeover},
		{"claim hold: a deliver phase that began its commit goes on", testClaimHoldDeliver},
		{"claim hold: a unit that left the inventory fails the job", testClaimUnitGone},
		{"claim hold: the store refuses a hold that no claim gives", testClaimHoldHostile},
		{"claim defer: a phase that waits leaves its pool free and says why", testDefer},
		{"claim defer: the claim after the pause runs the phase", testDeferEnds},
		{"claim defer: a freeze after the pause clears the reason", testDeferThenHold},
		{"claim defer: the store refuses a wait that no claim gives", testDeferHostile},
		{"claim gates: the answer of the guard decides each claim", testClaimGates},
		{"claim gates: a guard that cannot read the gates gives the phase back", testClaimGatesUnreadable},
		{"claim gates: a job whose gates cannot be read waits longer each time", testClaimUnreadWaits},
		{"claim gates: the wait of such a job has two limits", testClaimUnreadLimits},
		{"claim gates: the jobs behind such a job run", testClaimUnreadOthers},
		{"claim gates: a takeover of a job whose gates cannot be read gets no wait", testClaimUnreadTakeover},
		{"claim gates: such a wait keeps the runners that refused the phase away", testClaimUnreadKeepsRefusal},
		{"claim gates: a gate saved after a claim stops the takeover", testClaimGateTakeover},
		{"claim gates: a job that needs a missing part of the server fails", testClaimMissingPart},
		{"claim gates: a write-back meets the parts and the gates of its own only", testClaimWriteBack},
		{"claim gates: a spec that hides a phase that changes does not pass the guard", testClaimHiddenChange},
	}
}

// switchGates is a job.GateGuard whose answer a case sets between its calls.
type switchGates struct {
	mu       sync.Mutex
	enforced []job.EnforcedGate
	err      error
	// missing is the answer of MissingParts.
	missing error
	asked   []string
}

// Enforced implements job.GateGuard.
func (g *switchGates) Enforced(_ context.Context, unit identity.Object) ([]job.EnforcedGate, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.asked = append(g.asked, unit.String())

	return g.enforced, g.err
}

// MissingParts implements job.GateGuard.
func (g *switchGates) MissingParts() error {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.missing
}

// set makes enforced and err the next answer.
func (g *switchGates) set(enforced []job.EnforcedGate, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.enforced, g.err = enforced, err
}

// errGateStore is the error of a guard that cannot read the gates. Its text
// holds a detail that the refusal must not show.
var errGateStore = errors.New("gate store down: dsn=" + fakecred.URL("postgres", "ada", "hunter2", "db", ""))

// gateAt returns an enforced gate id at the decision point point.
func gateAt(id, point string) job.EnforcedGate {
	return job.EnforcedGate{Scope: "unit:acme/opentofu/network", ID: id, Point: point}
}

// moreGates is more gates than fit in the reason of a refused claim: it has room
// for 7 gates of gateAt.
const moreGates = 12

func manyGates() []job.EnforcedGate {
	gates := make([]job.EnforcedGate, moreGates)
	for i := range gates {
		gates[i] = gateAt("g"+strconv.Itoa(i), "state.write")
	}

	return gates
}

// claimGateCase is one answer of the guard and what the claim must do.
type claimGateCase struct {
	name     string
	enforced []job.EnforcedGate
	err      error
	// nilGuard builds the claimer with no guard.
	nilGuard bool
	// refused is true when the claim must fail the phase.
	refused bool
	// reason is a text that the reason of the refused phase holds.
	reason string
}

func claimGateTable() []claimGateCase {
	return []claimGateCase{
		{"no gate", nil, nil, false, false, ""},
		{"a gate in evaluate mode is not in the list", []job.EnforcedGate{}, nil, false, false, ""},
		{
			"an enforced gate at state.write saved after the start",
			[]job.EnforcedGate{gateAt("no-plans", "state.write")},
			nil, false, true,
			"no-plans at state.write",
		},
		{
			"an enforced gate at change.propose saved after the start",
			[]job.EnforcedGate{gateAt("review-first", "change.propose")},
			nil, false, true,
			"review-first at change.propose",
		},
		{
			"an enforced gate at change.planned saved after the start",
			[]job.EnforcedGate{gateAt("small-plan", "change.planned")},
			nil, false, true,
			"small-plan at change.planned",
		},
		{
			"an enforced gate at change.apply saved after the start",
			[]job.EnforcedGate{gateAt("last-look", "change.apply")},
			nil, false, true,
			"last-look at change.apply",
		},
		{
			"a gate at a decision point that the claimer does not know",
			[]job.EnforcedGate{gateAt("odd", "state.read")},
			nil, false, true, "odd at state.read",
		},
		{"a claimer with no guard", nil, nil, true, true, "the server has no gate guard"},
		{"more gates than the reason names", manyGates(), nil, false, true, "; more gates that cover the unit: 5"},
	}
}

// testClaimGates starts a job for each answer of the guard, sets the answer
// after the start, and claims the phase. An empty list lets the claim run. Any
// other answer fails the phase with a reason that names the gates and writes
// a denied runner:claim entry, and the runner gets no phase.
func testClaimGates(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, tc := range claimGateTable() {
		guard := &switchGates{mu: sync.Mutex{}, enforced: nil, err: nil, missing: nil, asked: nil}

		var c *job.DurableClaimer
		if tc.nilGuard {
			c = job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, nil)
		} else {
			c = job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard)
		}

		// The start met no gate. The gate comes after it, before the claim.
		j := dispatched(t, h, f, plannedJob{unit: unitName(i), op: job.OperationRefresh, steps: changeSteps()})
		guard.set(tc.enforced, tc.err)

		a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))

		if !tc.refused {
			if err != nil || a.Job.ID != j.ID {
				t.Fatalf("%s: Claim = %s, %v; want the phase of job %s", tc.name, a.Job.ID, err, j.ID)
			}

			assertState(t, h, j.ID, job.StateRunning)

			continue
		}

		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("%s: Claim = %s, %v; want durable.ErrNoWork", tc.name, a.Job.ID, err)
		}

		checkGateRefusal(t, h, f, &j, &tc)
	}
}

// testClaimMissingPart proves that the claim fails a job that needs a part that
// the server does not have, although the start stored the job and no gate covers
// its unit. The runner gets no phase.
func testClaimMissingPart(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, missing := range []error{job.ErrNoSource, job.ErrNoResourceClaim} {
		guard := &switchGates{mu: sync.Mutex{}, enforced: nil, err: nil, missing: missing, asked: nil}
		c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard)
		j := dispatched(t, h, f, plannedJob{unit: unitName(i), op: job.OperationRefresh, steps: changeSteps()})

		a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("%v: Claim = %s, %v; want durable.ErrNoWork", missing, a.Job.ID, err)
		}

		checkGateRefusal(t, h, f, &j, &claimGateCase{
			name: missing.Error(), enforced: nil, err: nil, nilGuard: false, refused: true, reason: missing.Error(),
		})
	}
}

// testClaimHiddenChange proves that the claim judges the phases of a job and not
// its spec alone. A restore or a server of another version could store an apply
// phase under a spec that says that the job only plans. A missing part and a gate
// after the plan each refuse it. A job that only plans passes both.
func testClaimHiddenChange(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	late := []job.EnforcedGate{gateAt("no-applies", "change.apply")}

	for i, tc := range []struct {
		name     string
		op       job.Operation
		purpose  job.Purpose
		phase    job.PhaseKind
		missing  error
		enforced []job.EnforcedGate
		reason   string
	}{
		{"plan, missing part", job.OperationPlan, "", job.PhaseApply, job.ErrNoSource, nil, job.ErrNoSource.Error()},
		{
			"drift check, missing part", job.OperationRefresh, job.PurposeDriftCheck, job.PhaseApply,
			job.ErrNoSource, nil, job.ErrNoSource.Error(),
		},
		{
			"apply as a drift check, missing part", job.OperationApply, job.PurposeDriftCheck, job.PhaseApply,
			job.ErrNoSource, nil, job.ErrNoSource.Error(),
		},
		{
			"plan with a phase of an unknown kind", job.OperationPlan, "", "destroy",
			job.ErrNoSource, nil, job.ErrNoSource.Error(),
		},
		{"plan with a deliver phase", job.OperationPlan, "", job.PhaseDeliver, job.ErrNoSource, nil, job.ErrNoSource.Error()},
		{
			"drift check with a deliver phase", job.OperationRefresh, job.PurposeDriftCheck, job.PhaseDeliver,
			job.ErrNoSource, nil, job.ErrNoSource.Error(),
		},
		{"plan, late gate", job.OperationPlan, "", job.PhaseApply, nil, late, "no-applies"},
		{"a true plan", job.OperationPlan, "", job.PhasePlan, job.ErrNoSource, late, ""},
	} {
		guard := &switchGates{mu: sync.Mutex{}, enforced: tc.enforced, err: nil, missing: tc.missing, asked: nil}
		c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard)

		unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unitName(i))
		if err != nil {
			t.Fatalf("CreateUnit = %v", err)
		}

		j := newJob(unit, tc.op, "")
		j.Spec.Purpose = tc.purpose
		j.Phases = j.Phases[:1]
		j.Phases[0].Kind = tc.phase
		stored := create(t, h, fixture{fence: f.fence, unit: unit}, j, dispatchOf(j))

		a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&stored)))

		if tc.reason == "" {
			if err != nil || a.Job.ID != stored.ID {
				t.Fatalf("%s: Claim = %s, %v; want the plan phase", tc.name, a.Job.ID, err)
			}

			continue
		}

		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("%s: Claim = %s, %v; want durable.ErrNoWork", tc.name, a.Job.ID, err)
		}

		checkGateRefusal(t, h, f, &stored, &claimGateCase{
			name: tc.name, enforced: nil, err: nil, nilGuard: false, refused: true, reason: tc.reason,
		})
	}
}

// testClaimWriteBack proves that a write-back meets no missing part and no gate after
// the plan, because it changes no resource. A runner that claims its deliver phase
// meets both: only the server delivers.
func testClaimWriteBack(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	late := []job.EnforcedGate{gateAt("no-applies", "change.apply")}
	early := []job.EnforcedGate{gateAt("no-writes", "state.write")}

	for i, tc := range []struct {
		name     string
		server   bool
		missing  error
		enforced []job.EnforcedGate
		reason   string
	}{
		{"the server, missing part and late gate", true, job.ErrNoSource, late, ""},
		{"the server, early gate", true, nil, early, "no-writes"},
		{"a runner, missing part", false, job.ErrNoSource, nil, job.ErrNoSource.Error()},
		{"a runner, late gate", false, nil, late, "no-applies"},
	} {
		guard := &switchGates{mu: sync.Mutex{}, enforced: tc.enforced, err: nil, missing: tc.missing, asked: nil}
		c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard)

		unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unitName(i))
		if err != nil {
			t.Fatalf("CreateUnit = %v", err)
		}

		j := newJob(unit, job.OperationApply, "")
		j.Spec.Executor, j.Spec.Delivery = job.ExecutorWriteBack, job.DeliveryReviewRequest
		j.Phases = j.Phases[:1]
		j.Phases[0].Kind = job.PhaseDeliver

		d := dispatchOf(j)
		d.Kind = runnerKind(j)

		if tc.server {
			d.Kind = job.KindWriteBack
		}

		stored := create(t, h, fixture{fence: f.fence, unit: unit}, j, d)

		a, err := c.Claim(t.Context(), request(runnerOne, longRenew, d.Kind))

		if tc.reason == "" {
			if err != nil || a.Job.ID != stored.ID {
				t.Fatalf("%s: Claim = %s, %v; want the deliver phase", tc.name, a.Job.ID, err)
			}

			continue
		}

		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("%s: Claim = %s, %v; want durable.ErrNoWork", tc.name, a.Job.ID, err)
		}

		checkGateRefusal(t, h, f, &stored, &claimGateCase{
			name: tc.name, enforced: nil, err: nil, nilGuard: false, refused: true, reason: tc.reason,
		})
	}
}

// errGateStoreLines is a guard error with the connection string of
// errGateStore and a CR LF that starts a false log line.
var errGateStoreLines = fmt.Errorf("%w\r\nlevel=INFO msg=forged", errGateStore)

// rawLog is a slog.Handler that keeps the raw text of each attribute value,
// with no quote, as a log handler that writes raw text gets it.
type rawLog struct {
	mu     sync.Mutex
	values []string
}

// Enabled implements slog.Handler.
func (*rawLog) Enabled(context.Context, slog.Level) bool { return true }

// Handle implements slog.Handler.
func (l *rawLog) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	r.Attrs(func(a slog.Attr) bool {
		l.values = append(l.values, a.Key+"="+a.Value.String())

		return true
	})

	return nil
}

// WithAttrs implements slog.Handler.
func (l *rawLog) WithAttrs([]slog.Attr) slog.Handler { return l }

// WithGroup implements slog.Handler.
func (l *rawLog) WithGroup(string) slog.Handler { return l }

// check fails t when the log of the guard error does not name the job and the
// cause, or holds a CR, an LF or the password of the connection string.
func (l *rawLog) check(t *testing.T, id string) {
	t.Helper()

	l.mu.Lock()
	defer l.mu.Unlock()

	all := strings.Join(l.values, " ")
	if strings.ContainsAny(all, "\r\n") || strings.Contains(all, "hunter2") {
		t.Fatalf("log values = %q, want one line with no password", l.values)
	}

	for _, want := range []string{"job=" + id, "unit=", "gate store down"} {
		if !strings.Contains(all, want) {
			t.Fatalf("log values = %q, want %q", l.values, want)
		}
	}
}

// testClaimGatesUnreadable proves that a guard that cannot read the gates,
// with or without a gate in its answer, does not fail the job and does not let
// the claim run: the claim gives the phase back, the error shows no detail of
// the cause, and the claim after the guard recovers takes the phase.
func testClaimGatesUnreadable(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, enforced := range [][]job.EnforcedGate{nil, {gateAt("no-plans", "state.write")}} {
		guard := &switchGates{mu: sync.Mutex{}, enforced: nil, err: nil, missing: nil, asked: nil}
		logs := &rawLog{mu: sync.Mutex{}, values: nil}
		c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard, job.WithClaimerLogger(slog.New(logs)))

		j := dispatched(t, h, f, plannedJob{unit: unitName(i), op: job.OperationRefresh, steps: changeSteps()})
		guard.set(enforced, errGateStoreLines)

		a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
		if err == nil || errors.Is(err, durable.ErrNoWork) || a.Job.ID != "" {
			t.Fatalf("case %d: Claim = %s, %v; want an error and no phase", i, a.Job.ID, err)
		}

		if strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("case %d: the error %q shows the detail of the guard error", i, err)
		}

		logs.check(t, string(j.ID))

		got := jobOf(t, h, j.ID)
		if got.State == job.StateFailed || got.Phases[0].Claims != 0 {
			t.Fatalf("case %d: job = %s, %d claims; want not failed and no claim", i, got.State, got.Phases[0].Claims)
		}

		guard.set(nil, nil)

		recovered := h
		recovered.Claimer = c

		a, err = claimAgain(t, recovered, runnerOne, runnerKind(&j))
		if err != nil || a.Job.ID != j.ID {
			t.Fatalf("case %d: Claim after the guard recovers = %s, %v; want job %s",
				i, a.Job.ID, err, j.ID)
		}
	}
}

// checkGateRefusal checks the job, the operation and the audit entry of a
// claim that the gates refused.
func checkGateRefusal(t *testing.T, h Harness, f fixture, j *job.Job, tc *claimGateCase) {
	t.Helper()

	got := jobOf(t, h, j.ID)
	if got.State != job.StateFailed || !strings.Contains(got.Reason, tc.reason) ||
		!strings.HasPrefix(got.Reason, "the claim is refused") || got.Phases[0].Claims != 0 {
		t.Fatalf("%s: job = %s, reason %q, %d claims; want failed with no claim and a reason with %q",
			tc.name, got.State, got.Reason, got.Phases[0].Claims, tc.reason)
	}

	// The reason is a fixed text: no detail of the cause of a guard error.
	if strings.Contains(got.Reason, "hunter2") {
		t.Fatalf("%s: the reason %q shows the detail of the guard error", tc.name, got.Reason)
	}

	op, err := h.Durable.Get(t.Context(), durable.ID(got.Phases[0].Operation))
	if err != nil || op.State != durable.StateFailed {
		t.Fatalf("%s: operation = %s, %v; want failed", tc.name, op.State, err)
	}

	checkDeniedEntry(t, h, f, &got, tc.name)
}

// checkDeniedEntry checks that the refused claim of j wrote one denied
// runner:claim entry of runner-1 with the reason of the job.
func checkDeniedEntry(t *testing.T, h Harness, f fixture, j *job.Job, name string) {
	t.Helper()

	var denied []audit.Entry

	entries := claimEntriesOf(t, h, f)
	for i := range entries {
		if entries[i].JobID == string(j.ID) {
			denied = append(denied, entries[i])
		}
	}

	if len(denied) != 1 || denied[0].Outcome != audit.OutcomeDenied || denied[0].Reason != j.Reason ||
		denied[0].Subject != runnerOne || denied[0].Object != j.Spec.Unit.String() {
		t.Fatalf("%s: runner:claim entries of the job = %+v, want one denied entry of runner-1 with the reason",
			name, denied)
	}
}

// testClaimGateTakeover proves that a takeover meets the gates too: the first
// claim runs, a gate is saved, and the claim after the lapse of the first
// lease fails the phase. A plan phase changes nothing, so the takeover would
// run the phase again without the gate.
func testClaimGateTakeover(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	guard := &switchGates{mu: sync.Mutex{}, enforced: nil, err: nil, missing: nil, asked: nil}
	c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard)

	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})

	a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
	if err != nil {
		t.Fatalf("first Claim = %v", err)
	}

	lapse(t, h, &a)
	guard.set([]job.EnforcedGate{gateAt("no-plans", "state.write")}, nil)

	ctx, cancel := context.WithTimeout(t.Context(), claimWait)
	defer cancel()

	// The lapsed claim frees the operation at the clock of the store, so the
	// takeover asks until the claimer takes the operation and refuses it.
	for got := jobOf(t, h, j.ID); got.State != job.StateFailed; got = jobOf(t, h, j.ID) {
		if _, err = c.Claim(ctx, request(runnerTwo, time.Minute, runnerKind(&j))); err != nil &&
			!errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("takeover Claim = %v, want durable.ErrNoWork", err)
		}

		if ctx.Err() != nil {
			t.Fatalf("job after the takeover = %s, want failed by the gate", got.State)
		}

		pause(t, pollEvery)
	}

	got := jobOf(t, h, j.ID)
	if !strings.Contains(got.Reason, "no-plans at state.write") || got.Phases[0].Claims != 1 {
		t.Fatalf("job after the takeover = reason %q, %d claims; want the gate and the first claim only",
			got.Reason, got.Phases[0].Claims)
	}
}
