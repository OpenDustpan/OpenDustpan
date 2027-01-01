package gatetest

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// RunBreakGlassStore executes the conformance cases of gate.BreakGlassStore
// against harnesses from newHarness. The Store of each harness must implement
// gate.BreakGlassStore, and its Domain must implement Auditor, with Entries
// that return the entries of the action gate.BreakGateErrorAction. The cases
// check the issue with its audit entry, the single use, the window of 15
// minutes, the one pass and the age of 24 hours of a decision record, the match of the whole key and of the namespace,
// one winner of
// parallel uses, the rollback of a failed use, the fence and the refusal of a
// pass that no constructor made.
func RunBreakGlassStore(t *testing.T, newHarness Factory) {
	t.Helper()

	cases := []struct {
		name string
		run  func(t *testing.T, e *bgEnv)
	}{
		{"an issue stores the pass with its audit entry", bgIssueStores},
		{"a use stores the record and the entry of the use", bgUseStores},
		{"a pass is used once", bgUsedOnce},
		{"the window is 15 minutes", bgWindow},
		{"the whole key matches", bgWholeKey},
		{"a pass of another namespace is not found", bgOtherNamespace},
		{"one winner of parallel uses", bgParallelUse},
		{"a failed check rolls the use back", bgCheckRollsBack},
		{"a bad record of the use rolls the use back", bgBadUseRecord},
		{"a bad entry of the issue stores no pass", bgBadIssueEntry},
		{"a stale fence stores and uses nothing", bgStaleFence},
		{"an issue stores the answer of its request", bgIssueCompletion},
		{"an issue whose key another request took stores no pass", bgIssueLostKey},
		{"a pass for final or unanswered gates stays one", bgFinalGates},
		{"a used pass ID is ErrConflict", bgUsedID},
		{"a record gives one pass", bgOnePassOfRecord},
		{"one winner of parallel issues for a record", bgParallelIssue},
		{"a record gives no pass after 24 hours", bgOldRecord},
		{"a record that the namespace does not hold gives no pass", bgNoRecord},
		{"a pass that no constructor made is refused", bgZeroPass},
		{"a pass ID that is not valid is refused", bgBadID},
		{"a use with no check is refused", bgNoCheck},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, newBGEnv(t, newHarness(t)))
		})
	}
}

// bgEnv is one case of RunBreakGlassStore: a store with the namespaces acme
// and globex.
type bgEnv struct {
	t      *testing.T
	h      Harness
	passes gate.BreakGlassStore
	audit  Auditor
	acme   namespace.Fence
	globex namespace.Fence
}

func newBGEnv(t *testing.T, h Harness) *bgEnv {
	t.Helper()

	a, ok := h.Domain.(Auditor)
	if !ok {
		t.Fatal("the Domain of a break-glass harness must implement Auditor")
	}

	passes, ok := h.Store.(gate.BreakGlassStore)
	if !ok {
		t.Fatal("the Store of a break-glass harness must implement gate.BreakGlassStore")
	}

	e := &bgEnv{t: t, h: h, passes: passes, audit: a, acme: zeroFence(), globex: zeroFence()}

	var err error

	if e.acme, err = h.Domain.CreateNamespace(t.Context(), "acme"); err != nil {
		t.Fatalf("CreateNamespace(acme) = %v", err)
	}

	if e.globex, err = h.Domain.CreateNamespace(t.Context(), "globex"); err != nil {
		t.Fatalf("CreateNamespace(globex) = %v", err)
	}

	return e
}

// bgT0 is the time of the issue of the passes of the cases.
func bgT0() time.Time { return time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC) }

// bgHolder is the stable ID of the holder of the passes of the cases.
const bgHolder = "prn-alice"

// bgUnit returns the unit web of ns with the stable ID ws-web.
func bgUnit(t *testing.T, ns namespace.Name) identity.Object {
	t.Helper()

	u, err := identity.UnitObject("opentofu", ns, "web")
	if err != nil {
		t.Fatal(err)
	}

	return u.WithUnitID("ws-web")
}

// key returns the key of bgHolder for the unit web of ns and the kind apply.
func (e *bgEnv) key(ns namespace.Name) gate.BreakGlassKey {
	e.t.Helper()

	k, err := gate.NewBreakGlassKey(bgHolder, bgUnit(e.t, ns), gate.OperationApply)
	if err != nil {
		e.t.Fatalf("NewBreakGlassKey = %v", err)
	}

	return k
}

// pass returns a new pass of acme for bgHolder and the kind apply. The store
// holds the decision record that it names, of the time of the issue.
func (e *bgEnv) pass() gate.BreakGlassPass {
	e.t.Helper()

	return e.passOf(e.refusal("acme", bgT0()))
}

// refusal stores a decision record in ns, of the time at, and returns its ID.
func (e *bgEnv) refusal(ns namespace.Name, at time.Time) gate.RecordID {
	e.t.Helper()

	rec := stateWriteRecord(e.t, ns, at)
	if err := e.h.Store.Records().Put(e.t.Context(), rec, e.fence(ns)); err != nil {
		e.t.Fatalf("Records().Put = %v", err)
	}

	return rec.ID
}

// passOf returns a new pass of acme for the decision record id.
func (e *bgEnv) passOf(id gate.RecordID) gate.BreakGlassPass {
	e.t.Helper()

	p, err := gate.NewBreakGlassPass("incident 42: the gate text is broken", e.key("acme"), id, bgT0())
	if err != nil {
		e.t.Fatalf("NewBreakGlassPass = %v", err)
	}

	return p
}

func (e *bgEnv) fence(ns namespace.Name) namespace.Fence {
	if ns == "globex" {
		return e.globex
	}

	return e.acme
}

// bgEntry returns a valid audit entry of the issue of a pass in ns.
func bgEntry(ns namespace.Name) audit.Entry {
	return audit.Entry{
		At: bgT0(), Namespace: ns, Subject: "alice", IDPSubject: "", TokenID: "",
		Action: gate.BreakGateErrorAction, Object: "opentofu/" + ns.String() + "/web", Version: "", ValuePath: "",
		ValueCount: nil,
		Changes:    []audit.Change{{Key: "step", Old: nil, New: "issue", Layer: "", TakesEffect: ""}},
		SourceIP:   "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindOverride,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "ws-web", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindPerson, JobID: "", Reason: "", Origin: nil,
	}
}

// issue issues a pass of acme and fails the case on an error.
func (e *bgEnv) issue() gate.BreakGlassPass {
	e.t.Helper()

	p := e.pass()
	if err := e.passes.IssueBreakGlassPass(e.t.Context(), p, e.acme, bgEntry("acme")); err != nil {
		e.t.Fatalf("IssueBreakGlassPass = %v", err)
	}

	return p
}

// record returns a new record in ns, at the time at, that names the pass id.
func (e *bgEnv) record(ns namespace.Name, id string, at time.Time) gate.Record {
	e.t.Helper()

	rec := stateWriteRecord(e.t, ns, at)
	rec.BreakGlass = id
	rec.Result = gate.ResultWarn

	return rec
}

func acceptPass(gate.BreakGlassPass) error { return nil }

// use uses the pass id with key in ns at at, with a check that accepts each
// pass, and returns the record of the use.
func (e *bgEnv) use(ns namespace.Name, id string, key gate.BreakGlassKey, at time.Time) (gate.Record, error) {
	e.t.Helper()

	rec := e.record(ns, id, at)
	_, err := e.passes.UseBreakGlassPass(e.t.Context(), key, rec, e.fence(ns), acceptPass)

	return rec, err
}

// steps returns the steps of the break-glass entries of acme: "issue" for an
// issue and "use" for the entry of a use.
func (e *bgEnv) steps() []string {
	e.t.Helper()

	got, err := e.audit.Entries(e.t.Context(), "acme")
	if err != nil {
		e.t.Fatalf("Entries(acme) = %v", err)
	}

	var out []string

	for i := range got {
		if got[i].Action != gate.BreakGateErrorAction {
			continue
		}

		for _, c := range got[i].Changes {
			switch c.Key {
			case "step":
				out = append(out, c.New)
			case "pass.id":
				out = append(out, "use")
			default:
			}
		}
	}

	return out
}

// hasRecord reports whether ns holds the record id.
func (e *bgEnv) hasRecord(ns namespace.Name, id gate.RecordID) bool {
	e.t.Helper()

	_, err := e.h.Store.Records().Get(e.t.Context(), ns, id)
	if errors.Is(err, gate.ErrNotFound) {
		return false
	}

	if err != nil {
		e.t.Fatalf("Records().Get = %v", err)
	}

	return true
}

func bgIssueStores(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	if got := e.steps(); !slices.Equal(got, []string{"issue"}) {
		t.Errorf("entries = %q, want the one entry of the issue", got)
	}

	var found gate.BreakGlassPass

	rec := e.record("acme", p.ID(), bgT0().Add(time.Minute))
	keep := func(got gate.BreakGlassPass) error {
		found = got

		return nil
	}

	if _, err := e.passes.UseBreakGlassPass(t.Context(), p.Key(), rec, e.acme, keep); err != nil {
		t.Fatalf("UseBreakGlassPass = %v", err)
	}

	if found.ID() != p.ID() || found.Key() != p.Key() || found.Reason() != p.Reason() ||
		found.Record() != p.Record() || !found.IssuedAt().Equal(p.IssuedAt()) {
		t.Errorf("the check got %+v, want the issued pass %+v", found, p)
	}
}

// bgFinalGates checks that the store keeps if a pass also passes a final gate
// of the installation or a gate that nobody evaluated, in both directions. A store that loses the value gives
// a pass more or less than the person got.
func bgFinalGates(t *testing.T, e *bgEnv) {
	t.Helper()

	plain := e.pass()
	if plain.FinalGates() || plain.UnansweredGates() {
		t.Fatal("a new pass passes a final or an unanswered gate, want no")
	}

	passes := []gate.BreakGlassPass{plain, e.pass().WithFinalGates(), e.pass().WithUnansweredGates()}
	for i := range passes {
		p := &passes[i]
		if err := e.passes.IssueBreakGlassPass(t.Context(), *p, e.acme, bgEntry("acme")); err != nil {
			t.Fatalf("IssueBreakGlassPass = %v", err)
		}

		var found gate.BreakGlassPass

		check := func(got gate.BreakGlassPass) error {
			found = got

			return nil
		}

		used, err := e.passes.UseBreakGlassPass(
			t.Context(), p.Key(), e.record("acme", p.ID(), bgT0().Add(time.Minute)), e.acme, check,
		)
		if err != nil {
			t.Fatalf("UseBreakGlassPass = %v", err)
		}

		if found.FinalGates() != p.FinalGates() || used.FinalGates() != p.FinalGates() {
			t.Errorf("final gates of the check = %v and of the use = %v, want %v",
				found.FinalGates(), used.FinalGates(), p.FinalGates())
		}

		if found.UnansweredGates() != p.UnansweredGates() || used.UnansweredGates() != p.UnansweredGates() {
			t.Errorf("unanswered gates of the check = %v and of the use = %v, want %v",
				found.UnansweredGates(), used.UnansweredGates(), p.UnansweredGates())
		}
	}
}

func bgUseStores(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	rec, err := e.use("acme", p.ID(), p.Key(), bgT0().Add(time.Minute))
	if err != nil {
		t.Fatalf("UseBreakGlassPass = %v", err)
	}

	if !e.hasRecord("acme", rec.ID) {
		t.Error("the record of the use is not stored")
	}

	if got := e.steps(); !slices.Equal(got, []string{"issue", "use"}) {
		t.Errorf("entries = %q, want the entries of the issue and of the use", got)
	}
}

func bgUsedOnce(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	if _, err := e.use("acme", p.ID(), p.Key(), bgT0()); err != nil {
		t.Fatalf("first use = %v", err)
	}

	rec, err := e.use("acme", p.ID(), p.Key(), bgT0().Add(time.Minute))
	if !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("second use = %v, want ErrNotFound", err)
	}

	if e.hasRecord("acme", rec.ID) {
		t.Error("a refused use stored its record")
	}

	if got := e.steps(); !slices.Equal(got, []string{"issue", "use"}) {
		t.Errorf("entries = %q, want no entry of the refused use", got)
	}
}

func bgWindow(t *testing.T, e *bgEnv) {
	t.Helper()

	for name, tc := range map[string]struct {
		after time.Duration
		ok    bool
	}{
		"before the issue":       {after: -time.Millisecond, ok: false},
		"at the issue":           {after: 0, ok: true},
		"one millisecond before": {after: gate.BreakGlassPassWindow - time.Millisecond, ok: true},
		"at the end":             {after: gate.BreakGlassPassWindow, ok: false},
		"after the end":          {after: gate.BreakGlassPassWindow + time.Hour, ok: false},
	} {
		p := e.issue()

		_, err := e.use("acme", p.ID(), p.Key(), bgT0().Add(tc.after))
		if tc.ok && err != nil {
			t.Errorf("%s: use = %v, want nil", name, err)
		}

		if !tc.ok && !errors.Is(err, gate.ErrNotFound) {
			t.Errorf("%s: use = %v, want ErrNotFound", name, err)
		}
	}
}

func bgWholeKey(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()
	at := bgT0().Add(time.Minute)
	k := p.Key()

	for name, key := range map[string]gate.BreakGlassKey{
		"another holder":         {Holder: "prn-bob", Namespace: k.Namespace, UnitID: k.UnitID, Kind: k.Kind},
		"a prefix of the holder": {Holder: "prn-ali", Namespace: k.Namespace, UnitID: k.UnitID, Kind: k.Kind},
		"another unit":           {Holder: k.Holder, Namespace: k.Namespace, UnitID: "ws-other", Kind: k.Kind},
		"a prefix of the unit":   {Holder: k.Holder, Namespace: k.Namespace, UnitID: "ws-we", Kind: k.Kind},
		"another kind":           {Holder: k.Holder, Namespace: k.Namespace, UnitID: k.UnitID, Kind: gate.OperationDestroy},
	} {
		if _, err := e.use("acme", p.ID(), key, at); !errors.Is(err, gate.ErrNotFound) {
			t.Errorf("%s: use = %v, want ErrNotFound", name, err)
		}
	}

	if _, err := e.use("acme", gate.NewPassID(), k, at); !errors.Is(err, gate.ErrNotFound) {
		t.Errorf("an ID that no issue stored: use = %v, want ErrNotFound", err)
	}

	// The refused uses changed nothing: the pass still works for its key.
	if _, err := e.use("acme", p.ID(), k, at); err != nil {
		t.Errorf("use with the whole key after the refusals = %v, want nil", err)
	}
}

func bgOtherNamespace(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	key := p.Key()
	key.Namespace = "globex"

	if _, err := e.use("globex", p.ID(), key, bgT0()); !errors.Is(err, gate.ErrNotFound) {
		t.Errorf("use in globex of a pass of acme = %v, want ErrNotFound", err)
	}

	// A key of acme with a record of globex is refused before the store
	// reads a row.
	if _, err := e.use("globex", p.ID(), p.Key(), bgT0()); !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("use with a key of acme and a record of globex = %v, want ErrInvalid", err)
	}
}

func bgParallelUse(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	const n = 8

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
		errs []error
	)

	start := make(chan struct{})

	for range n {
		rec := e.record("acme", p.ID(), bgT0().Add(time.Minute))

		wg.Go(func() {
			<-start

			_, err := e.passes.UseBreakGlassPass(t.Context(), p.Key(), rec, e.acme, acceptPass)

			mu.Lock()
			defer mu.Unlock()

			if err == nil {
				wins++
			} else if !errors.Is(err, gate.ErrNotFound) {
				errs = append(errs, err)
			}
		})
	}

	close(start)
	wg.Wait()

	if wins != 1 {
		t.Errorf("%d of %d parallel uses won, want exactly 1", wins, n)
	}

	for _, err := range errs {
		t.Errorf("a parallel use failed with %v, want ErrNotFound", err)
	}

	if got := e.steps(); !slices.Equal(got, []string{"issue", "use"}) {
		t.Errorf("entries = %q, want one entry of a use", got)
	}
}

var errHostileCheck = errors.New("the check refuses the pass")

func bgCheckRollsBack(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()
	rec := e.record("acme", p.ID(), bgT0())

	var checked gate.BreakGlassPass

	_, err := e.passes.UseBreakGlassPass(t.Context(), p.Key(), rec, e.acme, func(found gate.BreakGlassPass) error {
		checked = found

		return errHostileCheck
	})
	if !errors.Is(err, errHostileCheck) {
		t.Fatalf("use with a failing check = %v, want the error of the check", err)
	}

	if checked.ID() != p.ID() {
		t.Errorf("the check got the pass %q, want %q", checked.ID(), p.ID())
	}

	if e.hasRecord("acme", rec.ID) {
		t.Error("a rolled-back use stored its record")
	}

	if got := e.steps(); !slices.Equal(got, []string{"issue"}) {
		t.Errorf("entries = %q, want no entry of the rolled-back use", got)
	}

	// The pass stays unused.
	if _, err = e.use("acme", p.ID(), p.Key(), bgT0()); err != nil {
		t.Errorf("use after the rollback = %v, want nil", err)
	}
}

func bgBadUseRecord(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	// The first use stores a record. A second pass whose use names the same
	// record ID fails at the insert of the record, after the row is marked:
	// the transaction rolls back and the second pass stays unused.
	first, err := e.use("acme", p.ID(), p.Key(), bgT0())
	if err != nil {
		t.Fatal(err)
	}

	q := e.issue()
	rec := e.record("acme", q.ID(), bgT0())
	rec.ID = first.ID

	_, err = e.passes.UseBreakGlassPass(t.Context(), q.Key(), rec, e.acme, acceptPass)
	if !errors.Is(err, gate.ErrConflict) {
		t.Fatalf("use with a used record ID = %v, want ErrConflict", err)
	}

	_, err = e.use("acme", q.ID(), q.Key(), bgT0())
	if err != nil {
		t.Errorf("use after the rollback = %v, want nil", err)
	}
}

func bgBadIssueEntry(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.pass()
	bad := bgEntry("acme")
	bad.Subject = ""

	if err := e.passes.IssueBreakGlassPass(t.Context(), p, e.acme, bad); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("issue with a bad entry = %v, want audit.ErrInvalidEntry", err)
	}

	other := bgEntry("globex")
	if err := e.passes.IssueBreakGlassPass(t.Context(), p, e.acme, other); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("issue with an entry of another namespace = %v, want ErrInvalid", err)
	}

	if _, err := e.use("acme", p.ID(), p.Key(), bgT0()); !errors.Is(err, gate.ErrNotFound) {
		t.Errorf("use of a pass whose issue failed = %v, want ErrNotFound", err)
	}

	if got := e.steps(); len(got) != 0 {
		t.Errorf("entries = %q, want none", got)
	}
}

// issuedText names the pass of an issue.
func issuedText(result any) (string, bool) {
	pass, ok := result.(gate.BreakGlassPass)

	return pass.ID(), ok
}

// bgIssueCompletion checks that the issue stores the answer of a keyed request in
// its transaction, from the pass.
func bgIssueCompletion(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.pass()
	k := begin(t, e.h, "issue", issuedText)

	if err := e.passes.IssueBreakGlassPass(k.ctx(t), p, e.acme, bgEntry("acme")); err != nil {
		t.Fatalf("IssueBreakGlassPass = %v", err)
	}

	k.wantReplay(t, e.h, p.ID())
}

// bgIssueLostKey checks that no pass stays when a retry took the key of the
// request before its write.
func bgIssueLostKey(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.pass()
	k := begin(t, e.h, "lost-issue", issuedText)
	start(t, e.h, k.ref, completionTime().Add(idempotency.PendingTTL+time.Second))

	err := e.passes.IssueBreakGlassPass(k.ctx(t), p, e.acme, bgEntry("acme"))
	wantErr(t, "IssueBreakGlassPass(lost record)", err, idempotency.ErrLost)

	if _, err = e.use("acme", p.ID(), p.Key(), bgT0()); !errors.Is(err, gate.ErrNotFound) {
		t.Errorf("use of a pass whose issue failed = %v, want ErrNotFound", err)
	}

	if got := e.steps(); len(got) != 0 {
		t.Errorf("entries = %q, want none", got)
	}
}

func bgStaleFence(t *testing.T, e *bgEnv) {
	t.Helper()

	stale, p := e.acme, e.pass()

	bumped, err := e.h.Domain.BumpFence(t.Context(), stale)
	if err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	err = e.passes.IssueBreakGlassPass(t.Context(), p, stale, bgEntry("acme"))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("issue with a stale fence = %v, want namespace.ErrFenced", err)
	}

	err = e.passes.IssueBreakGlassPass(t.Context(), p, e.globex, bgEntry("acme"))
	if !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("issue with the fence of another namespace = %v, want ErrInvalid", err)
	}

	e.acme = bumped
	q := e.issue()

	rec := e.record("acme", q.ID(), bgT0())
	_, err = e.passes.UseBreakGlassPass(t.Context(), q.Key(), rec, stale, acceptPass)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("use with a stale fence = %v, want namespace.ErrFenced", err)
	}

	_, err = e.use("acme", q.ID(), q.Key(), bgT0())
	if err != nil {
		t.Errorf("use with the fresh fence after the refusal = %v, want nil", err)
	}

	if _, err = e.use("acme", p.ID(), p.Key(), bgT0()); !errors.Is(err, gate.ErrNotFound) {
		t.Errorf("use of the pass of the refused issue = %v, want ErrNotFound", err)
	}
}

func bgUsedID(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	again, err := gate.LoadBreakGlassPass(p.ID(), p.Reason(), p.Key(), e.refusal("acme", bgT0()), bgT0())
	if err != nil {
		t.Fatalf("LoadBreakGlassPass = %v", err)
	}

	err = e.passes.IssueBreakGlassPass(t.Context(), again, e.acme, bgEntry("acme"))
	if !errors.Is(err, gate.ErrConflict) {
		t.Errorf("issue of a used ID = %v, want ErrConflict", err)
	}

	if got := e.steps(); !slices.Equal(got, []string{"issue"}) {
		t.Errorf("entries = %q, want no entry of the refused issue", got)
	}
}

func bgZeroPass(t *testing.T, e *bgEnv) {
	t.Helper()

	var zero gate.BreakGlassPass

	err := e.passes.IssueBreakGlassPass(t.Context(), zero, e.acme, bgEntry("acme"))
	if !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("issue of a zero pass = %v, want ErrInvalid", err)
	}

	got := e.steps()
	if len(got) != 0 {
		t.Errorf("entries = %q, want none", got)
	}
}

func bgBadID(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()

	for _, id := range []string{
		"", "bgp-", "bgp-short", "bgp-ABCDEFGHIJKLMNOPQRST", "bgp-aaaaaaaaaaaaaaaaaaa'", "x' OR '1'='1",
		p.ID() + "0", p.ID() + "\n", "audit-1",
	} {
		if _, err := e.use("acme", id, p.Key(), bgT0()); !errors.Is(err, gate.ErrInvalid) {
			t.Errorf("use(%q) = %v, want ErrInvalid", id, err)
		}
	}

	if _, err := e.use("acme", p.ID(), p.Key(), bgT0()); err != nil {
		t.Errorf("use with the valid ID after the refusals = %v, want nil", err)
	}
}

func bgNoCheck(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()
	rec := e.record("acme", p.ID(), bgT0())

	if _, err := e.passes.UseBreakGlassPass(t.Context(), p.Key(), rec, e.acme, nil); !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("use with no check = %v, want ErrInvalid", err)
	}

	if _, err := e.use("acme", p.ID(), p.Key(), bgT0()); err != nil {
		t.Errorf("use with a check after the refusal = %v, want nil", err)
	}
}

// wantNoIssue fails the case when the issue of a pass for the record id is not
// refused with want, or when it writes an audit entry.
func (e *bgEnv) wantNoIssue(what string, id gate.RecordID, want error) {
	e.t.Helper()

	before := e.steps()

	err := e.passes.IssueBreakGlassPass(e.t.Context(), e.passOf(id), e.acme, bgEntry("acme"))
	if !errors.Is(err, want) {
		e.t.Errorf("issue for %s = %v, want %v", what, err, want)
	}

	if got := e.steps(); !slices.Equal(got, before) {
		e.t.Errorf("entries after the refused issue for %s = %q, want %q", what, got, before)
	}
}

// bgOnePassOfRecord checks that a record gives no second pass, before and after
// the use of the first one, and that another record gives its own.
func bgOnePassOfRecord(t *testing.T, e *bgEnv) {
	t.Helper()

	p := e.issue()
	e.wantNoIssue("a record with an unused pass", p.Record(), gate.ErrPassIssued)

	if _, err := e.use("acme", p.ID(), p.Key(), bgT0()); err != nil {
		t.Fatalf("use of the first pass = %v, want nil", err)
	}

	e.wantNoIssue("a record with a used pass", p.Record(), gate.ErrPassIssued)
	e.issue()
}

// bgParallelIssue checks that parallel issues for one record give one pass.
func bgParallelIssue(t *testing.T, e *bgEnv) {
	t.Helper()

	const n = 8

	var wg sync.WaitGroup

	id, start, errs := e.refusal("acme", bgT0()), make(chan struct{}), make(chan error, n)

	for range n {
		p := e.passOf(id)

		wg.Go(func() {
			<-start

			errs <- e.passes.IssueBreakGlassPass(t.Context(), p, e.acme, bgEntry("acme"))
		})
	}

	close(start)
	wg.Wait()
	close(errs)

	wins := 0

	for err := range errs {
		if err == nil {
			wins++
		} else if !errors.Is(err, gate.ErrPassIssued) {
			t.Errorf("a parallel issue failed with %v, want ErrPassIssued", err)
		}
	}

	if got := e.steps(); wins != 1 || !slices.Equal(got, []string{"issue"}) {
		t.Errorf("%d of %d parallel issues won with the entries %q, want 1 and one entry", wins, n, got)
	}
}

// bgOldRecord checks the age of the record at the issue. A record of exactly 24
// hours still gives a pass, and so does a record of a clock that is a little ahead.
func bgOldRecord(t *testing.T, e *bgEnv) {
	t.Helper()

	last := bgT0().Add(-gate.BreakGlassRecordWindow)

	e.wantNoIssue("a record that is too old", e.refusal("acme", last.Add(-time.Millisecond)), gate.ErrRecordTooOld)

	p := e.passOf(e.refusal("acme", last))
	if err := e.passes.IssueBreakGlassPass(t.Context(), p, e.acme, bgEntry("acme")); err != nil {
		t.Errorf("issue for a record of 24 hours = %v, want nil", err)
	}

	ahead := bgT0().Add(gate.BreakGlassClockTolerance)

	e.wantNoIssue("a record of the future", e.refusal("acme", ahead.Add(time.Millisecond)), gate.ErrRecordTooOld)

	p = e.passOf(e.refusal("acme", ahead))
	if err := e.passes.IssueBreakGlassPass(t.Context(), p, e.acme, bgEntry("acme")); err != nil {
		t.Errorf("issue for a record of a clock that is 5 minutes ahead = %v, want nil", err)
	}
}

// bgNoRecord checks that a pass names a record of its own namespace.
func bgNoRecord(t *testing.T, e *bgEnv) {
	t.Helper()

	e.wantNoIssue("a record that does not exist", gate.NewRecordID(), gate.ErrNotFound)
	e.wantNoIssue("a record of another namespace", e.refusal("globex", bgT0()), gate.ErrNotFound)
}
