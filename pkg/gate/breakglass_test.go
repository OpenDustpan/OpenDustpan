package gate_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const bgBroken = `context.unit.nothing == "x"`

// bgNow is the time of the issue of the passes in the tests.
func bgNow() time.Time { return time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC) }

var errDiskGone = errors.New("disk gone")

// bgPasses is the pass store of the tests: the SQLite adapter, with counts.
// failWith makes each Use fail. lie makes the store call the check with the
// pass that lie gives, as a store whose statement matches too much would.
// skipCheck makes the store skip the check and return the pass that lie
// gives, as a hostile store would.
type bgPasses struct {
	inner gate.BreakGlassStore

	mu     sync.Mutex
	issued int
	used   int

	calls     atomic.Int64
	failWith  error
	lie       func() gate.BreakGlassPass
	skipCheck bool
}

func newBGPasses(inner gate.BreakGlassStore) *bgPasses {
	return &bgPasses{
		inner: inner, mu: sync.Mutex{}, issued: 0, used: 0, calls: atomic.Int64{}, failWith: nil, lie: nil,
		skipCheck: false,
	}
}

func (b *bgPasses) IssueBreakGlassPass(
	ctx context.Context, p gate.BreakGlassPass, fence namespace.Fence, e audit.Entry,
) error {
	if err := b.inner.IssueBreakGlassPass(ctx, p, fence, e); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.issued++

	return nil
}

func (b *bgPasses) UseBreakGlassPass(
	ctx context.Context, key gate.BreakGlassKey, rec gate.Record, fence namespace.Fence,
	check func(gate.BreakGlassPass) error,
) (gate.BreakGlassPass, error) {
	b.calls.Add(1)

	if b.failWith != nil {
		return gate.BreakGlassPass{}, b.failWith
	}

	inner := check
	if b.lie != nil {
		inner = func(gate.BreakGlassPass) error {
			if b.skipCheck {
				return nil
			}

			return check(b.lie())
		}
	}

	p, err := b.inner.UseBreakGlassPass(ctx, key, rec, fence, inner)
	if err != nil {
		return gate.BreakGlassPass{}, err
	}

	b.mu.Lock()
	b.used++
	b.mu.Unlock()

	if b.lie != nil {
		return b.lie(), nil
	}

	return p, nil
}

// unused counts the passes that no Use used.
func (b *bgPasses) unused() int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.issued - b.used
}

// bgEnv is a service with a pass store and a clock that the test moves.
type bgEnv struct {
	swEnv

	store *bgPasses
	clock *time.Time
	// last is the ID of the last pass that issue issued.
	last *string
}

// newBGEnv returns a bgEnv whose pass store is the SQLite adapter, changed by
// setup when it is not nil.
func newBGEnv(t *testing.T) bgEnv {
	t.Helper()

	return newBGEnvWith(t, nil, nil)
}

func newBGEnvWith(t *testing.T, wrap func(*sqlite.Store) gate.Store, setup func(*bgPasses)) bgEnv {
	t.Helper()

	return newBGEnvFrom(t, swUnits{ids: nil, collections: nil, labels: nil}, wrap, setup)
}

// newBGEnvUnits is newBGEnv with the unit source units.
func newBGEnvUnits(t *testing.T, units gate.UnitSource) bgEnv {
	t.Helper()

	return newBGEnvFrom(t, units, nil, nil)
}

func newBGEnvFrom(
	t *testing.T, units gate.UnitSource, wrap func(*sqlite.Store) gate.Store, setup func(*bgPasses),
) bgEnv {
	t.Helper()

	now := bgNow()
	passes := newBGPasses(nil)

	e := newBreakGlassSWEnv(t, swSetup{
		units:     units,
		engineErr: nil,
		checkErr:  nil,
		wrap:      wrap,
		kinds:     fixedKind("production"),
		producers: nil,
		breakGlass: func(st *sqlite.Store) gate.BreakGlassStore {
			passes.inner = st
			if setup != nil {
				setup(passes)
			}

			return passes
		},
		now: func() time.Time { return now },
	})

	last := gate.NewPassID()

	return bgEnv{swEnv: e, store: passes, clock: &now, last: &last}
}

// bgUnit returns the unit "name" of acme with the stable ID id.
func bgUnit(t *testing.T, name, id string) identity.Object {
	t.Helper()

	u, err := identity.UnitObject("opentofu", "acme", name)
	if err != nil {
		t.Fatal(err)
	}

	return u.WithUnitID(id)
}

// bgPass makes a pass and fails the test on an error.
func bgPass(
	t *testing.T, holder string, kind gate.OperationKind, unit identity.Object, at time.Time,
) gate.BreakGlassPass {
	t.Helper()

	key, err := gate.NewBreakGlassKey(holder, unit, kind)
	if err != nil {
		t.Fatalf("NewBreakGlassKey: %v", err)
	}

	p, err := gate.NewBreakGlassPass("incident 42: the gate text is broken", key, gate.NewRecordID(), at)
	if err != nil {
		t.Fatalf("NewBreakGlassPass: %v", err)
	}

	return p
}

// bgIssueEntry returns the audit entry of the issue of a pass in acme.
func bgIssueEntry() audit.Entry {
	e := swEntry()
	e.Action, e.Kind, e.Object = gate.BreakGateErrorAction, audit.KindOverride, "opentofu/acme/web"

	return e
}

// change returns a write change of alice with the last pass that issue
// issued, for the unit web.
func (e bgEnv) change(t *testing.T) gate.Change {
	t.Helper()

	c := swChange(t, e.fence)
	c.Subject.PrincipalID = "prn-alice"
	c.Units = []identity.Object{bgUnit(t, "web", "ws-test-web")}
	c.Operation = gate.OperationApply
	c.BreakGlass = *e.last

	return c
}

func (e bgEnv) issue(t *testing.T, holder string, kind gate.OperationKind, unit identity.Object) gate.BreakGlassPass {
	t.Helper()

	p := bgPass(t, holder, kind, unit, bgNow())
	if err := e.store.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
		t.Fatal(err)
	}

	*e.last = p.ID()

	return p
}

func TestBreakGlassErrorPassesOnce(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	d, err := e.svc.Evaluate(t.Context(), e.change(t))
	if err != nil {
		t.Fatalf("Evaluate(error gate, valid pass) = %v, want nil", err)
	}

	// The state guard admits only allow and warn, so a passed write is a
	// warning. The gate error stays in the unit results of the record.
	if d.Result != gate.ResultWarn {
		t.Errorf("Decision.Result = %q, want warn: the write passed", d.Result)
	}

	rec := e.newestRecord(t)
	if rec.Result != gate.ResultWarn {
		t.Errorf("Record.Result = %q, want warn", rec.Result)
	}

	hasErr := func(g gate.PolicyResult) bool { return g.Error }
	if len(rec.Units) != 1 || !slices.ContainsFunc(rec.Units[0].Gates, hasErr) {
		t.Errorf("Record.Units = %+v, want the gate error in the unit results", rec.Units)
	}

	if rec.BreakGlass != *e.last {
		t.Errorf("Record.BreakGlass = %q, want %q: the next record names the pass", rec.BreakGlass, *e.last)
	}

	if !slices.ContainsFunc(rec.Units[0].Gates, func(g gate.PolicyResult) bool { return g.BrokenBy == *e.last }) {
		t.Errorf("Record.Units = %+v, want the gate in error broken by the pass", rec.Units)
	}

	if e.store.unused() != 0 {
		t.Errorf("unused passes = %d, want 0", e.store.unused())
	}
}

func TestBreakGlassReplayRefuses(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	if _, err := e.svc.Evaluate(t.Context(), e.change(t)); err != nil {
		t.Fatal(err)
	}

	_, err := e.svc.Evaluate(t.Context(), e.change(t))
	if !errors.Is(err, gate.ErrRuleFailed) {
		t.Fatalf("second Evaluate = %v, want ErrRuleFailed: a pass is used once", err)
	}

	var refusal *gate.RefusalError
	const noValidMessage = "No valid break-glass pass: it is missing, used or expired."

	if !errors.As(err, &refusal) || !slices.Contains(refusal.Messages, noValidMessage) {
		t.Errorf("refusal = %v, want the message %q", err, noValidMessage)
	}

	// Only the record of the use names the pass: a refused attempt names no
	// pass, so a caller cannot make a record name a pass that it did not use.
	for _, r := range e.records(t) {
		if (r.BreakGlass != "") != (r.Result == gate.ResultWarn) {
			t.Errorf("Record.BreakGlass = %q (result %q), want the pass on the passed record only",
				r.BreakGlass, r.Result)
		}
	}

	// Both records have the same time (fixed clock), so pick the refused
	// record by the ID that the refusal names.
	if refusal == nil {
		return
	}

	var found bool

	for _, r := range e.records(t) {
		if r.ID != refusal.Record {
			continue
		}

		found = true

		if r.Result != gate.ResultError {
			t.Errorf("refused record Result = %q, want error", r.Result)
		}
	}

	if !found {
		t.Errorf("no record with ID %q: the refusal names a missing record", refusal.Record)
	}
}

func TestBreakGlassExpiryRefuses(t *testing.T) {
	t.Parallel()

	for name, after := range map[string]time.Duration{
		"at 15 minutes":    gate.BreakGlassPassWindow,
		"after 15 minutes": gate.BreakGlassPassWindow + time.Second,
	} {
		e := newBGEnv(t)
		e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
		e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

		*e.clock = bgNow().Add(after)

		if _, err := e.svc.Evaluate(t.Context(), e.change(t)); !errors.Is(err, gate.ErrRuleFailed) {
			t.Errorf("%s: Evaluate = %v, want ErrRuleFailed", name, err)
		}
	}

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	*e.clock = bgNow().Add(gate.BreakGlassPassWindow - time.Second)

	if _, err := e.svc.Evaluate(t.Context(), e.change(t)); err != nil {
		t.Errorf("just before 15 minutes: Evaluate = %v, want nil", err)
	}
}

func TestBreakGlassBadReasonRefuses(t *testing.T) {
	t.Parallel()

	web := bgUnit(t, "web", "ws-test-web")
	rec := gate.NewRecordID()

	key, err := gate.NewBreakGlassKey("prn-alice", web, gate.OperationApply)
	if err != nil {
		t.Fatal(err)
	}

	for name, reason := range map[string]string{
		"empty":         "",
		"501 chars":     strings.Repeat("a", 501),
		"newline":       "line one\nline two",
		"tab":           "a\tb",
		"NUL":           "a\x00b",
		"escape":        "a\x1b[31mb",
		"DEL":           "a\x7fb",
		"C1 control":    "a\u0085b",
		"bidi override": "a\u202eb",
		"line sep":      "a\u2028b",
		"invalid UTF-8": "a\xffb",
	} {
		_, err = gate.NewBreakGlassPass(reason, key, rec, bgNow())
		if !errors.Is(err, gate.ErrInvalid) {
			t.Errorf("%s: NewBreakGlassPass = %v, want ErrInvalid", name, err)
		}
	}

	if _, err = gate.NewBreakGlassPass(strings.Repeat("é", 500), key, rec, bgNow()); err != nil {
		t.Errorf("500 characters: NewBreakGlassPass = %v, want nil", err)
	}

	noID, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	ns := identity.NamespaceObject("acme")

	for name, tc := range map[string]struct {
		kind   gate.OperationKind
		holder string
		unit   identity.Object
		record gate.RecordID
		at     time.Time
	}{
		"unknown kind":         {"explode", "prn-alice", web, rec, bgNow()},
		"empty kind":           {"", "prn-alice", web, rec, bgNow()},
		"empty holder":         {gate.OperationApply, "", web, rec, bgNow()},
		"holder with newline":  {gate.OperationApply, "prn-al\nice", web, rec, bgNow()},
		"holder that is no ID": {gate.OperationApply, "alice", web, rec, bgNow()},
		"holder of 129 bytes":  {gate.OperationApply, "prn-" + strings.Repeat("a", 125), web, rec, bgNow()},
		"holder with a slash":  {gate.OperationApply, "prn-a/b", web, rec, bgNow()},
		"unit without its ID":  {gate.OperationApply, "prn-alice", noID, rec, bgNow()},
		"unit ID with a space": {gate.OperationApply, "prn-alice", bgUnit(t, "web", "ws test"), rec, bgNow()},
		"object that no unit":  {gate.OperationApply, "prn-alice", ns, rec, bgNow()},
		"no record":            {gate.OperationApply, "prn-alice", web, "", bgNow()},
		"record that is no ID": {gate.OperationApply, "prn-alice", web, "audit-1", bgNow()},
		"zero issue time":      {gate.OperationApply, "prn-alice", web, rec, time.Time{}},
	} {
		k, keyErr := gate.NewBreakGlassKey(tc.holder, tc.unit, tc.kind)
		if keyErr == nil {
			_, keyErr = gate.NewBreakGlassPass("reason", k, tc.record, tc.at)
		}

		if !errors.Is(keyErr, gate.ErrInvalid) {
			t.Errorf("%s: NewBreakGlassKey and NewBreakGlassPass = %v, want ErrInvalid", name, keyErr)
		}
	}

	// A key that no constructor made is checked again by the pass.
	for name, k := range map[string]gate.BreakGlassKey{
		"no holder":           {Holder: "", Namespace: "acme", UnitID: "ws-test-web", Kind: gate.OperationApply},
		"no namespace":        {Holder: "prn-alice", Namespace: "", UnitID: "ws-test-web", Kind: gate.OperationApply},
		"the installation":    {Holder: "prn-alice", Namespace: "@server", UnitID: "ws-test-web", Kind: gate.OperationApply},
		"a unit ID with a LF": {Holder: "prn-alice", Namespace: "acme", UnitID: "ws\nweb", Kind: gate.OperationApply},
		"no kind":             {Holder: "prn-alice", Namespace: "acme", UnitID: "ws-test-web", Kind: ""},
	} {
		if _, err = gate.NewBreakGlassPass("reason", k, rec, bgNow()); !errors.Is(err, gate.ErrInvalid) {
			t.Errorf("%s: NewBreakGlassPass = %v, want ErrInvalid", name, err)
		}
	}
}

func TestBreakGlassDenyStillRefuses(t *testing.T) {
	t.Parallel()

	web := bgUnit(t, "web", "ws-test-web")

	for name, tc := range map[string]struct {
		extra func(t *testing.T, e bgEnv)
		want  error
	}{
		"a deny next to a gate in error": {
			extra: func(t *testing.T, e bgEnv) {
				t.Helper()

				e.putGate(t, newSWGate(atUnit, "no-apply", "", gate.OutcomeDeny, "no"))
			},
			want: gate.ErrDenied,
		},
		"an approval next to a gate in error": {
			extra: func(t *testing.T, e bgEnv) {
				t.Helper()

				e.putRule(t)
				e.putGate(t, newSWGate(atUnit, "needs-two", "", gate.ApprovalOutcome("two-eyes"), "review"))
			},
			want: gate.ErrRuleFailed,
		},
		// An approval gate whose message does not render still matched with
		// an approval: a pass must not pass it.
		"an approval whose message does not render": {
			extra: func(t *testing.T, e bgEnv) {
				t.Helper()

				e.putRule(t)
				e.putGate(t, newSWGate(atUnit, "needs-two", "", gate.ApprovalOutcome("two-eyes"), "review {{unit.nothing}}"))
			},
			want: gate.ErrRuleFailed,
		},
		// A matched gate whose message names an absent fact is a gate in
		// error, but it still matched with a deny: a pass must not pass it.
		"a deny whose message does not render": {
			extra: func(t *testing.T, e bgEnv) {
				t.Helper()

				e.putGate(t, newSWGate(atUnit, "no-writes", "", gate.OutcomeDeny, "no writes to {{unit.nothing}}"))
			},
			want: gate.ErrRuleFailed,
		},
	} {
		e := newBGEnv(t)
		e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
		tc.extra(t, e)
		e.issue(t, "prn-alice", gate.OperationApply, web)

		if _, err := e.svc.Evaluate(t.Context(), e.change(t)); !errors.Is(err, tc.want) {
			t.Errorf("%s: Evaluate = %v, want %v", name, err, tc.want)
		}

		if e.store.unused() != 1 || e.store.calls.Load() != 0 {
			t.Errorf(
				"%s: unused = %d, consumes = %d, want 1 and 0: no pass is used",
				name,
				e.store.unused(),
				e.store.calls.Load(),
			)
		}
	}

	// A deny alone, with no gate in error, also refuses and uses no pass.
	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "no-apply", "", gate.OutcomeDeny, "no"))
	e.issue(t, "prn-alice", gate.OperationApply, web)

	if _, err := e.svc.Evaluate(t.Context(), e.change(t)); !errors.Is(err, gate.ErrDenied) || e.store.unused() != 1 {
		t.Errorf("deny alone: Evaluate = %v, unused = %d, want ErrDenied and 1", err, e.store.unused())
	}
}

func TestBreakGlassEngineFailureStillRefuses(t *testing.T) {
	t.Parallel()

	passes := newBGPasses(nil)
	now := bgNow()
	e := newBreakGlassSWEnv(t, swSetup{
		units: swUnits{ids: nil, collections: nil, labels: nil}, engineErr: errEngineDown, checkErr: nil, wrap: nil,
		kinds: fixedKind("production"), producers: nil,
		breakGlass: func(st *sqlite.Store) gate.BreakGlassStore {
			passes.inner = st

			return passes
		},
		now: func() time.Time { return now },
	})
	e.putGate(t, newSWGate(atUnit, "any", "", gate.OutcomeDeny, "x"))

	p := bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow())
	if err := passes.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
		t.Fatal(err)
	}

	c := swChange(t, e.fence)
	c.Subject.PrincipalID = "prn-alice"
	c.Units = []identity.Object{bgUnit(t, "web", "ws-test-web")}
	c.Operation, c.BreakGlass = gate.OperationApply, p.ID()

	if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, gate.ErrUnavailable) || passes.calls.Load() != 0 {
		t.Fatalf("Evaluate = %v, uses = %d, want ErrUnavailable and 0", err, passes.calls.Load())
	}
}

// A break-glass pass covers a gate error, not a gate that reads state facts
// that the server could not read.
func TestBreakGlassMissingStateStillRefuses(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "keep", "context.state.available && context.state.resources > 0",
		gate.OutcomeDeny, "keep"))
	e.issue(t, "prn-alice", gate.OperationRollback, bgUnit(t, "web", "ws-test-web"))

	c := e.change(t)
	c.Operation = gate.OperationRollback
	c.State = &gate.StateChange{Current: "sv-current", Resources: 0, Removed: nil, Unavailable: "state read failed"}

	if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, gate.ErrRuleFailed) {
		t.Fatalf("Evaluate(missing state, valid pass) = %v, want ErrRuleFailed", err)
	}
}

func TestBreakGlassWrongUnitOrKindRefuses(t *testing.T) {
	t.Parallel()

	web := bgUnit(t, "web", "ws-test-web")

	for name, p := range map[string]struct {
		holder string
		kind   gate.OperationKind
		unit   identity.Object
	}{
		"another unit":                 {"prn-alice", gate.OperationApply, bgUnit(t, "other", "ws-test-other")},
		"another kind":                 {"prn-alice", gate.OperationDestroy, web},
		"another holder":               {"prn-bob", gate.OperationApply, web},
		"a prefix of the holder":       {"prn-alic", gate.OperationApply, web},
		"a name that looks like an ID": {"prn-alice", gate.OperationApply, bgUnit(t, "web", "web")},
		"a prefix of the unit ID":      {"prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-we")},
	} {
		e := newBGEnv(t)
		e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
		e.issue(t, p.holder, p.kind, p.unit)

		if _, err := e.svc.Evaluate(t.Context(), e.change(t)); !errors.Is(err, gate.ErrRuleFailed) {
			t.Errorf("%s: Evaluate = %v, want ErrRuleFailed", name, err)
		}

		if e.store.unused() != 1 {
			t.Errorf("%s: the pass of another key was used", name)
		}
	}
}

func TestBreakGlassChangeShapeRefuses(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))

	two := e.change(t)
	two.Units = append(two.Units, bgUnit(t, "other", "ws-test-other"))

	noID := e.change(t)
	noID.Units = []identity.Object{swUnit(t, "web")}

	badKind := e.change(t)
	badKind.Operation = "explode"

	service := e.change(t)
	service.Subject.Kind = gate.PrincipalService

	agent := e.change(t)
	agent.Subject.Kind = gate.PrincipalAgent

	noRecord := e.change(t)
	noRecord.Subject.PrincipalID = ""

	for name, c := range map[string]gate.Change{
		"two units": two, "unit with no ID": noID, "unknown kind": badKind, "a service": service,
		"an agent": agent, "a principal with no record": noRecord,
	} {
		_, err := e.svc.Evaluate(t.Context(), c)
		if !errors.Is(err, gate.ErrInvalid) {
			t.Errorf("%s: Evaluate = %v, want ErrInvalid", name, err)
		}

		// Bad client input is a refusal, not a fault of the server.
		var refusal *gate.RefusalError
		if !errors.As(err, &refusal) || refusal == nil {
			t.Errorf("%s: Evaluate = %v, want a *gate.RefusalError", name, err)
		}
	}

	if e.store.calls.Load() != 0 || len(e.records(t)) != 0 {
		t.Error("a change of a bad shape used a pass or wrote a record")
	}
}

func TestBreakGlassStoreErrorRefuses(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	e.store.failWith = errDiskGone

	if _, err := e.svc.Evaluate(t.Context(), e.change(t)); !errors.Is(err, gate.ErrUnavailable) {
		t.Fatalf("Evaluate = %v, want ErrUnavailable", err)
	}
}

func TestBreakGlassNoErrorNeedsNoPass(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)

	if _, err := e.svc.Evaluate(t.Context(), e.change(t)); err != nil {
		t.Fatalf("Evaluate(no gate in error) = %v, want nil", err)
	}

	if e.store.calls.Load() != 0 {
		t.Error("a write with no gate in error used a pass")
	}

	if rec := e.newestRecord(t); rec.BreakGlass != "" {
		t.Errorf("Record.BreakGlass = %q, want none: no gate was in error", rec.BreakGlass)
	}
}

func TestBreakGlassSkipPathUsesNoPass(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken-skip", bgBroken, gate.OutcomeDeny, "x").skippingErrors())
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	if _, err := e.svc.Evaluate(t.Context(), e.change(t)); err != nil {
		t.Fatalf("Evaluate(gate in error with onError skip) = %v, want nil", err)
	}

	if e.store.calls.Load() != 0 || e.store.unused() != 1 {
		t.Error("the skip path used a pass")
	}
}

// noRuleStore is a gate store whose configuration snapshot holds no approval
// rule, like a store that holds a gate from another version whose rule is
// gone.
type noRuleStore struct{ gate.Store }

func (n noRuleStore) Snapshot(ctx context.Context, scopes []gate.Scope) (gate.Config, error) {
	cfg, err := n.Store.Snapshot(ctx, scopes)
	cfg.ApprovalRules = nil

	return cfg, err
}

// TestBreakGlassMissingRuleStillRefuses checks that an approval gate whose
// rule is missing fails closed and that a valid pass does not pass it.
func TestBreakGlassMissingRuleStillRefuses(t *testing.T) {
	t.Parallel()

	e := newBGEnvWith(t, func(s *sqlite.Store) gate.Store { return noRuleStore{Store: s} }, nil)

	e.putRule(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	e.putGate(t, newSWGate(atUnit, "needs-gone", "", gate.ApprovalOutcome("two-eyes"), "review"))
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	if _, err := e.svc.Evaluate(t.Context(), e.change(t)); !errors.Is(err, gate.ErrRuleFailed) {
		t.Fatalf("Evaluate = %v, want ErrRuleFailed", err)
	}

	if e.store.unused() != 1 || e.store.calls.Load() != 0 {
		t.Errorf("unused = %d, uses = %d, want 1 and 0: no pass is used", e.store.unused(), e.store.calls.Load())
	}
}

// TestBreakGlassHostileStoreRefuses checks that the service checks the ID,
// the key, the namespace and the window of the pass that a store finds: a
// store whose statement matches a pass of another key, or an expired pass,
// does not let the write through. Each row runs twice. In the first run the
// store calls the check in its transaction: the check refuses, the store
// rolls back and the pass stays unused. In the second run the store skips
// the check: the service checks the pass that the store returns again.
func TestBreakGlassHostileStoreRefuses(t *testing.T) {
	t.Parallel()

	web := bgUnit(t, "web", "ws-test-web")

	for name, mk := range map[string]func(t *testing.T) gate.BreakGlassPass{
		"a pass of another holder": func(t *testing.T) gate.BreakGlassPass {
			t.Helper()

			return bgPass(t, "prn-bob", gate.OperationApply, web, bgNow())
		},
		"a pass of another operation": func(t *testing.T) gate.BreakGlassPass {
			t.Helper()

			return bgPass(t, "prn-alice", gate.OperationDestroy, web, bgNow())
		},
		"a pass of another unit": func(t *testing.T) gate.BreakGlassPass {
			t.Helper()

			return bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "other", "ws-test-other"), bgNow())
		},
		"a pass of another namespace": func(t *testing.T) gate.BreakGlassPass {
			t.Helper()

			u, err := identity.UnitObject("opentofu", "globex", "web")
			if err != nil {
				t.Fatal(err)
			}

			return bgPass(t, "prn-alice", gate.OperationApply, u.WithUnitID("ws-test-web"), bgNow())
		},
		"an expired pass": func(t *testing.T) gate.BreakGlassPass {
			t.Helper()

			return bgPass(t, "prn-alice", gate.OperationApply, web, bgNow().Add(-2*gate.BreakGlassPassWindow))
		},
		// The pass of the right key with another ID: the right row is not the
		// row that the store found.
		"a pass with another ID": func(t *testing.T) gate.BreakGlassPass {
			t.Helper()

			return bgPass(t, "prn-alice", gate.OperationApply, web, bgNow())
		},
	} {
		for _, skip := range []bool{false, true} {
			checkHostileStore(t, hostileStore{name: name, skip: skip, lie: func() gate.BreakGlassPass { return mk(t) }})
		}
	}
}

// hostileStore is one row of TestBreakGlassHostileStoreRefuses: the store
// finds the pass that lie gives, and with skip it skips the check.
type hostileStore struct {
	name string
	skip bool
	lie  func() gate.BreakGlassPass
}

// checkHostileStore runs one write through a gate in error with the store of
// h.
func checkHostileStore(t *testing.T, h hostileStore) {
	t.Helper()

	name, skip, lie := h.name, h.skip, h.lie

	e := newBGEnvWith(t, nil, func(b *bgPasses) {
		b.lie = lie
		b.skipCheck = skip
	})

	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	_, err := e.svc.Evaluate(t.Context(), e.change(t))
	if !errors.Is(err, gate.ErrUnavailable) {
		t.Errorf("%s (skip check %v): Evaluate = %v, want ErrUnavailable", name, skip, err)
	}

	var refusal *gate.RefusalError
	if !errors.As(err, &refusal) ||
		!slices.Contains(refusal.Messages, "The break-glass pass could not be checked, so the write is refused.") {
		t.Errorf("%s (skip check %v): refusal = %v, want the message of a pass that could not be checked",
			name, skip, err)
	}

	if skip {
		return
	}

	if e.store.unused() != 1 {
		t.Errorf("%s: unused = %d, want 1: the check in the transaction rolls the use back", name, e.store.unused())
	}

	if rec := e.newestRecord(t); rec.BreakGlass != "" || rec.Result != gate.ResultError {
		t.Errorf("%s: Record = %q %q, want the refused record with no pass", name, rec.BreakGlass, rec.Result)
	}
}

// TestBreakGlassWarnMessageFailureStillPasses checks that a matched warn gate
// whose message does not render is a gate in error that a pass lets through:
// only a deny or an approval that matched blocks the pass.
func TestBreakGlassWarnMessageFailureStillPasses(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	e.putGate(t, newSWGate(atUnit, "careful", "", gate.OutcomeWarn, "take care of {{unit.nothing}}"))
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	d, err := e.svc.Evaluate(t.Context(), e.change(t))
	if err != nil {
		t.Fatalf("Evaluate = %v, want nil: a warn gate in error passes with a pass", err)
	}

	if d.Result != gate.ResultWarn || e.store.unused() != 0 {
		t.Errorf("Result = %q, unused = %d, want warn and 0", d.Result, e.store.unused())
	}
}

// TestBreakGlassBadPassIDRefuses sends a hostile pass ID to the service.
// Each one is a refusal of the kind ErrInvalid before the store is read, and
// no pass is used.
func TestBreakGlassBadPassIDRefuses(t *testing.T) {
	t.Parallel()

	for name, id := range map[string]string{
		"an audit entry ID": "audit-1",
		"newline":           "bgp-aaaaaaaaaaaaaaaaaaa\n",
		"NUL":               "bgp-aaaaaaaaaaaaaaaaaaa\x00",
		"escape":            "bgp-aaaaaaaaaaaaaaaa\x1b[31m",
		"bidi override":     "bgp-aaaaaaaaaaaaaaaaaa\u202e",
		"too long":          "bgp-aaaaaaaaaaaaaaaaaaaaa",
		"too short":         "bgp-aaaaaaaaaaaaaaaaaaa",
		"upper case":        "bgp-AAAAAAAAAAAAAAAAAAAA",
		"invalid UTF-8":     "bgp-aaaaaaaaaaaaaaaaaaa\xff",
		"space":             "bgp-aaaaaaaaaa aaaaaaaaa",
		"slash":             "bgp-aaaaaaaaaa/aaaaaaaaa",
		"SQL text":          "bgp-' OR '1'='1' --aaaa",
		"another prefix":    "gdr-aaaaaaaaaaaaaaaaaaaa",
		"no prefix":         "aaaaaaaaaaaaaaaaaaaaaaaa",
	} {
		e := newBGEnv(t)
		e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
		e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

		c := e.change(t)
		c.BreakGlass = id

		_, err := e.svc.Evaluate(t.Context(), c)
		if !errors.Is(err, gate.ErrInvalid) {
			t.Errorf("%s: Evaluate = %v, want ErrInvalid", name, err)
		}

		var refusal *gate.RefusalError
		if !errors.As(err, &refusal) || refusal == nil {
			t.Errorf("%s: Evaluate = %v, want a *gate.RefusalError", name, err)
		}

		if e.store.unused() != 1 || e.store.calls.Load() != 0 || len(e.records(t)) != 0 {
			t.Errorf("%s: unused = %d, uses = %d, records = %d, want 1, 0 and 0",
				name, e.store.unused(), e.store.calls.Load(), len(e.records(t)))
		}
	}
}

// TestBreakGlassUseStoresRecordAndEntry checks that a passed write stores its
// record and the audit entry of the use in the transaction of the use: the
// record names the pass, and the entry of the kind override names the pass and
// the record.
func TestBreakGlassUseStoresRecordAndEntry(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
	p := e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	d, err := e.svc.Evaluate(t.Context(), e.change(t))
	if err != nil {
		t.Fatal(err)
	}

	recs := e.records(t)
	if len(recs) != 1 || recs[0].ID != d.Record || recs[0].BreakGlass != p.ID() {
		t.Fatalf("records = %+v, want the one record %q that names the pass", recs, d.Record)
	}

	checkUseEntry(t, e, map[string]string{
		"pass.id": p.ID(), "record.id": string(d.Record), "operation.kind": "apply",
		"gates.passed": recs[0].Units[0].Gates[0].Policy.String(),
	})
}

// checkUseEntry fails the test unless acme holds an entry of the use of a pass
// by alice, of the kind override, with the changes want.
func checkUseEntry(t *testing.T, e bgEnv, want map[string]string) {
	t.Helper()

	listing, err := e.swEnv.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	var use *audit.Entry

	for i := range listing.Entries {
		en := &listing.Entries[i]
		if en.Action == gate.BreakGateErrorAction && en.Kind == audit.KindOverride && en.Subject == "alice" {
			use = en
		}
	}

	if use == nil {
		t.Fatal("no audit entry of the use")
	}

	for _, c := range use.Changes {
		if w, ok := want[c.Key]; ok && c.New != w {
			t.Errorf("entry change %s = %q, want %q", c.Key, c.New, w)
		}

		delete(want, c.Key)
	}

	if len(want) != 0 {
		t.Errorf("entry lacks the changes %v", want)
	}
}

// TestBreakGlassNamedUnitUsesItsStableID checks the unit that a tool adapter
// names by name only: the service reads the stable ID of the unit from the unit
// source, and the pass is for that ID. A unit that has another ID now, or none,
// passes nothing.
func TestBreakGlassNamedUnitUsesItsStableID(t *testing.T) {
	t.Parallel()

	const ref = "opentofu:acme/web"

	for name, tc := range map[string]struct {
		ids  map[string]string
		want error
	}{
		"the unit of the pass":                    {map[string]string{ref: "ws-test-web"}, nil},
		"a unit made again under the same name":   {map[string]string{ref: "ws-test-new"}, gate.ErrRuleFailed},
		"a unit that the source knows with no ID": {nil, gate.ErrInvalid},
	} {
		e := newBGEnvUnits(t, swUnits{ids: tc.ids, collections: nil, labels: nil})
		e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))
		e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

		c := e.change(t)
		c.Units = []identity.Object{swUnit(t, "web")}

		if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, tc.want) {
			t.Errorf("%s: Evaluate = %v, want %v", name, err, tc.want)
		}

		if used := e.store.unused() == 0; used != (tc.want == nil) {
			t.Errorf("%s: pass used = %v, want %v", name, used, tc.want == nil)
		}
	}
}

// TestBreakGlassUnitSourceErrorRefuses checks that a unit source that does not
// answer refuses a write that names its unit by name and names a pass.
func TestBreakGlassUnitSourceErrorRefuses(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		units gate.UnitSource
		want  error
	}{
		"the source does not answer": {swFailingUnits{}, errUnitsDown},
		"the unit is unknown":        {swUnknownUnits{swUnits{ids: nil, collections: nil, labels: nil}}, gate.ErrInvalid},
	} {
		e := newBGEnvUnits(t, tc.units)
		e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

		c := e.change(t)
		c.Units = []identity.Object{swUnit(t, "web")}

		if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, tc.want) {
			t.Errorf("%s: Evaluate = %v, want %v", name, err, tc.want)
		}

		if e.store.unused() != 1 || e.store.calls.Load() != 0 {
			t.Errorf("%s: the pass was used or the pass store was read", name)
		}
	}
}

// TestBreakGlassFinalGateNeedsItsPass checks a gate of the installation in
// error at the use: a pass that does not pass a final gate leaves the refusal
// of the gate and stays unused, and a gate that is not final needs no more than
// a plain pass.
func TestBreakGlassFinalGateNeedsItsPass(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		at     string
		passes bool
		want   error
	}{
		"a final gate and a plain pass":     {atFinal, false, gate.ErrRuleFailed},
		"a final gate and its pass":         {atFinal, true, nil},
		"a gate that is not final":          {atInstallation, false, nil},
		"a gate of the unit and final pass": {atUnit, true, nil},
	} {
		e := newBGEnv(t)
		e.putGate(t, newSWGate(tc.at, "broken", bgBroken, gate.OutcomeDeny, "x"))

		p, err := gate.NewBreakGlassPass(
			"incident 42", bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow()).Key(),
			gate.NewRecordID(), bgNow(),
		)
		if err != nil {
			t.Fatal(err)
		}

		if tc.passes {
			p = p.WithFinalGates()
		}

		if err = e.store.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
			t.Fatal(err)
		}

		*e.last = p.ID()

		_, err = e.svc.Evaluate(t.Context(), e.change(t))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Evaluate = %v, want %v", name, err, tc.want)
		}

		if used := e.store.unused() == 0; used != (tc.want == nil) {
			t.Errorf("%s: pass used = %v, want %v", name, used, tc.want == nil)
		}

		var refusal *gate.RefusalError
		if errors.As(err, &refusal) && !slices.Contains(refusal.Messages,
			"The break-glass pass does not pass a final gate of the installation. The pass is not used.") {
			t.Errorf("%s: messages = %q, want the message of a final gate", name, refusal.Messages)
		}
	}
}
