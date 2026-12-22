package dustpan

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// sweepTestNow returns the fixed time of the sweep tests.
func sweepTestNow() time.Time {
	return time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)
}

// zeroCounts returns the counts of a sweep that has not run.
func zeroCounts() unmanaged.ScanCounts {
	return unmanaged.ScanCounts{
		Records: 0, Managed: 0, Elsewhere: 0, NotInAnyUnit: 0, LeftBehind: 0, ManagedTwice: 0,
		Resolved: 0, Rejected: 0, OutOfScope: 0,
	}
}

// noClaim returns a claim that names no operation.
func noClaim() durable.Claim {
	return durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}}
}

// namespaceFence returns the current fence of the namespace called name.
func namespaceFence(t *testing.T, f sweepFixture, name namespace.Name) namespace.Fence {
	t.Helper()

	ns, err := f.svc.namespaces.Get(t.Context(), name)
	if err != nil {
		t.Fatalf("namespace %q: %v", name, err)
	}

	return ns.Fence()
}

// fixtureDenials returns the denial writer of the sweep stores over the audit
// log of the fixture.
func fixtureDenials(f sweepFixture) *sweepDenials {
	return newSweepDenials(f.store, f.clock.Now, slog.New(slog.DiscardHandler)).
		withServer(f.store).
		withHome(&sweepHome{
			operations: f.store.DurableOperations(),
			scopes:     newSweepScopeReader(f.store.Runners(), f.svc.namespaces),
		})
}

// requireDenial fails the test when the audit log of ns does not hold exactly
// want denial entries, or when one of them does not name subject with the
// outcome of a failure and a reason.
func requireDenial(t *testing.T, f sweepFixture, ns namespace.Name, subject string, want int) {
	t.Helper()

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.denied" {
			continue
		}

		found++

		if e.Outcome != audit.OutcomeFailure || e.Subject != subject || e.Reason == "" {
			t.Fatalf("denial entry = %+v, want subject %q, the failure outcome and a reason", *e, subject)
		}
	}

	if found != want {
		t.Fatalf("denial entries = %d, want %d in %+v", found, want, listing.Entries)
	}
}

// sweepStateMove names the subject and the reason of a state move in the audit
// log.
type sweepStateMove struct {
	subject string
	reason  string
}

// requireStateMove fails the test when the audit log of ns does not hold
// exactly want entries with action "runner.sweep.state" and the subject and
// reason of move.
func requireStateMove(t *testing.T, f sweepFixture, ns namespace.Name, move sweepStateMove, want int) {
	t.Helper()

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.state" {
			continue
		}

		if e.Subject != move.subject || e.Reason != move.reason {
			continue
		}

		found++
	}

	if found != want {
		t.Fatalf("state move entries for %s %s = %d, want %d in %+v",
			move.subject, move.reason, found, want, listing.Entries)
	}
}

// stateEntry is the audit entry of a sweep state move in the namespace name.
func stateEntry(name namespace.Name) audit.Entry {
	return audit.Entry{
		At: sweepTestNow(), Namespace: name, Subject: "runner-1", IDPSubject: "", TokenID: "",
		Action: "runner.sweep.state", Object: "sweep:x", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// seedSweepTarget makes a sweep pool, a target on it and a cloud sweep in a
// fresh namespace, and returns the namespace name, the sweep and the pool ID.
func seedSweepTarget(t *testing.T, f sweepFixture) (namespace.Name, unmanaged.Scan, string) {
	t.Helper()

	ctx := t.Context()
	name := namespace.Name("acme-" + ident.NewID("ns"))

	ns, err := f.svc.namespaces.Create(ctx, name)
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	fence := ns.Fence()
	now := sweepTestNow()

	pool, err := f.store.Runners().CreatePool(ctx, runner.Pool{
		PodCheck:    "",
		ID:          "",
		Namespace:   name,
		Name:        "sweepers",
		Purpose:     runner.PurposeSweeps,
		Lease:       runner.DefaultLease,
		Concurrency: 2,
		Isolation:   []runner.Isolation{runner.IsolationKubernetes},
		GitCredentials: runner.GitCredentials{
			Mode:   runner.GitCredentialsForge,
			Helper: "",
		},
		CreatedAt: now,
		UpdatedAt: now,
	}, fence, []audit.Entry{stateEntry(name)})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}

	target := unmanaged.Target{
		Namespace: name, Name: "aws", Pool: "sweepers",
		Scopes: []unmanaged.TargetScope{
			{Provider: "aws", Scope: "111111111111", Regions: nil},
		},
		Command: []string{"inventory-sweep"}, Every: 24 * time.Hour, Timeout: 0, Enabled: true,
		ID: "",
	}

	err = f.store.UnmanagedScans().CreateTarget(ctx, target, fence, stateEntry(name))
	if err != nil {
		t.Fatalf("create target: %v", err)
	}

	scan, err := f.store.UnmanagedScans().StartScan(ctx, unmanaged.Scan{
		CreatedAt: now, EndedAt: time.Time{}, ID: "", Namespace: name, Target: "aws",
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts:   zeroCounts(),
		TargetID: "",
	}, fence, stateEntry(name))
	if err != nil {
		t.Fatalf("start scan: %v", err)
	}

	return name, scan, pool.ID
}

// claimOf returns a live durable claim for the sweep id of the pool.
func claimOf(t *testing.T, f sweepFixture, id, pool string) durable.Claim {
	t.Helper()

	op, err := f.store.DurableOperations().Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{runner.SweepKind(pool)}, MaxVersions: nil,
		Lease: time.Minute, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	if op.Key != id {
		t.Fatalf("claimed %q, want %q", op.Key, id)
	}

	return op.Claim
}

// sweepStateCase is one subtest of TestSweepState. Each case seeds its own
// namespace, so the cases do not share a sweep.
type sweepStateCase struct {
	name string
	run  func(t *testing.T, f sweepFixture, store *sweepStateStore)
}

// scanStatus returns the status of the sweep in the namespace.
func scanStatus(t *testing.T, f sweepFixture, ns namespace.Name, id string) unmanaged.ScanStatus {
	t.Helper()

	got, err := f.store.UnmanagedScans().Scan(t.Context(), ns, id)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	return got.Status
}

func runQueuedClaimed(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	if got := scanStatus(t, f, ns, scan.ID); got != unmanaged.ScanRunning {
		t.Fatalf("status = %q, want running", got)
	}

	// MarkClaimed applies dispatch then claim, so we expect two state move entries.
	requireStateMove(t, f, ns, sweepStateMove{subject: claim.Owner, reason: string(unmanaged.ScanEventDispatch)}, 1)
	requireStateMove(t, f, ns, sweepStateMove{subject: claim.Owner, reason: string(unmanaged.ScanEventClaim)}, 1)
}

// runStateEntryNamesToken proves that the runner.sweep.state entry of a move
// holds the token of the claim.
func runStateEntryNamesToken(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)

	if claim.Token <= 0 {
		t.Fatalf("claim token = %d, want a live token", claim.Token)
	}

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	want := strconv.FormatInt(claim.Token, 10)
	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		// The seed entries of the target and the sweep use the same action, and
		// they carry no claim: only the moves of the claim name its token.
		if e.Action != "runner.sweep.state" || e.Subject != claim.Owner || e.Reason == "" {
			continue
		}

		found++

		if e.TokenID != want {
			t.Fatalf("state entry token = %q, want %q in %+v", e.TokenID, want, *e)
		}
	}

	if found == 0 {
		t.Fatalf("no runner.sweep.state entry in %+v", listing.Entries)
	}
}

// runDispatchedClaimed proves that MarkClaimed on a dispatched sweep applies
// only the claim event: the sweep is running and the claimer wrote no dispatch
// entry.
func runDispatchedClaimed(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)

	_, err := f.store.UnmanagedScans().AdvanceScan(t.Context(), unmanaged.ScanAdvance{
		Namespace: ns, ID: scan.ID, Event: unmanaged.ScanEventDispatch,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, fence, stateEntry(ns))
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkClaimed on a dispatched sweep: %v", err)
	}

	if got := scanStatus(t, f, ns, scan.ID); got != unmanaged.ScanRunning {
		t.Fatalf("status = %q, want running", got)
	}

	requireStateMove(t, f, ns, sweepStateMove{subject: claim.Owner, reason: string(unmanaged.ScanEventDispatch)}, 0)
	requireStateMove(t, f, ns, sweepStateMove{subject: claim.Owner, reason: string(unmanaged.ScanEventClaim)}, 1)
}

func runRunningReleased(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	if err := store.MarkReleased(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkReleased: %v", err)
	}

	if got := scanStatus(t, f, ns, scan.ID); got != unmanaged.ScanDispatched {
		t.Fatalf("status = %q, want dispatched", got)
	}

	// MarkReleased applies release, so we expect one state move entry.
	requireStateMove(t, f, ns, sweepStateMove{subject: claim.Owner, reason: string(unmanaged.ScanEventRelease)}, 1)
}

func runEmptyID(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, _, _ := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)

	if err := store.MarkClaimed(t.Context(), "", noClaim(), fence); err == nil {
		t.Fatal("MarkClaimed with an empty ID: nil error, want an error")
	}

	if err := store.MarkReleased(t.Context(), "", noClaim(), fence); err == nil {
		t.Fatal("MarkReleased with an empty ID: nil error, want an error")
	}

	requireUnknownHomeDenial(
		t,
		f,
		ns,
		unknownHomeDenial{subject: "unknown-runner", reason: "", object: "sweep:invalid"},
		2,
	)
}

// unknownHomeDenial is the subject, the start of the reason and the object of a
// denial entry for a sweep of no known namespace.
type unknownHomeDenial struct {
	subject string
	reason  string
	object  string
}

// requireUnknownHomeDenial fails the test when the installation scope does not
// hold exactly want denial entries for a sweep of no known namespace under a
// fence of ns, with the subject and the object of w and a reason that starts
// with the reason of w. It fails also when ns holds a denial entry.
func requireUnknownHomeDenial(t *testing.T, f sweepFixture, ns namespace.Name, w unknownHomeDenial, want int) {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("installation entries: %v", err)
	}

	mark := fmt.Sprintf("the fence names namespace %s,", ns)
	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.denied" || !strings.Contains(e.Reason, mark) {
			continue
		}

		found++

		if e.Outcome != audit.OutcomeFailure || e.Subject != w.subject || e.Object != w.object ||
			!strings.HasPrefix(e.Reason, w.reason) {
			t.Fatalf("installation denial = %+v, want the failure outcome, subject %q, object %q and reason %q",
				*e, w.subject, w.object, w.reason)
		}
	}

	if found != want {
		t.Fatalf("installation denial entries under the fence of %s = %d, want %d", ns, found, want)
	}

	requireDenial(t, f, ns, w.subject, 0)
}

func runCRLFID(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, _, _ := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)

	if err := store.MarkClaimed(t.Context(), "scn\r\nx", noClaim(), fence); !errors.Is(err, runner.ErrSweepState) {
		t.Fatalf("MarkClaimed with CR and LF = %v, want runner.ErrSweepState", err)
	}

	requireUnknownHomeDenial(
		t,
		f,
		ns,
		unknownHomeDenial{subject: "unknown-runner", reason: denialSweepID + ";", object: "sweep:invalid"},
		1,
	)
}

// runReleaseCRLFID proves that MarkReleased refuses an ID with CR and LF in its
// own ID check. The reason of the denial names the ID check, so the case fails
// when only the sweep store refuses the ID.
func runReleaseCRLFID(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, _, _ := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)

	if err := store.MarkReleased(t.Context(), "scn\r\nx", noClaim(), fence); !errors.Is(err, runner.ErrSweepState) {
		t.Fatalf("MarkReleased with CR and LF = %v, want runner.ErrSweepState", err)
	}

	requireUnknownHomeDenial(
		t,
		f,
		ns,
		unknownHomeDenial{subject: "unknown-runner", reason: denialSweepID + ";", object: "sweep:invalid"},
		1,
	)
}

func runForeignFence(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	claim := claimOf(t, f, scan.ID, pool)
	foreignNs := namespace.Name("other")

	if _, err := f.svc.namespaces.Create(t.Context(), foreignNs); err != nil {
		t.Fatalf("create foreign namespace: %v", err)
	}

	foreign := namespaceFence(t, f, foreignNs)

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, foreign); err == nil {
		t.Fatal("MarkClaimed under a foreign fence: nil error, want an error")
	}

	// The denial belongs to the namespace of the sweep, not to the foreign one.
	requireDenial(t, f, ns, claim.Owner, 1)
}

// TestSweepDenialForeignFenceOwnNamespace proves that a refusal under a fence
// of another namespace writes its denial into the namespace of the sweep, and
// writes nothing into the foreign namespace.
func TestSweepDenialForeignFenceOwnNamespace(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	store := newSweepStateStore(f.store.UnmanagedScans(), f.clock.Now, fixtureDenials(f))

	ns, scan, pool := seedSweepTarget(t, f)
	claim := claimOf(t, f, scan.ID, pool)
	foreignNs := namespace.Name("other-" + ident.NewID("ns"))

	if _, err := f.svc.namespaces.Create(t.Context(), foreignNs); err != nil {
		t.Fatalf("create foreign namespace: %v", err)
	}

	err := store.MarkClaimed(t.Context(), scan.ID, claim, namespaceFence(t, f, foreignNs))
	if !errors.Is(err, runner.ErrSweepState) {
		t.Fatalf("MarkClaimed under a foreign fence = %v, want runner.ErrSweepState", err)
	}

	requireDenial(t, f, ns, claim.Owner, 1)
	requireDenial(t, f, foreignNs, claim.Owner, 0)
}

// TestSweepDenialForeignFenceUnknownSweep proves that a refusal under a fence
// of another namespace, for a claim that names no operation, writes nothing
// into that namespace: the namespace of the sweep is not known, so the entry
// goes to the installation scope.
func TestSweepDenialForeignFenceUnknownSweep(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	store := newSweepStateStore(f.store.UnmanagedScans(), f.clock.Now, fixtureDenials(f))
	foreignNs := namespace.Name("other-" + ident.NewID("ns"))

	if _, err := f.svc.namespaces.Create(t.Context(), foreignNs); err != nil {
		t.Fatalf("create foreign namespace: %v", err)
	}

	if err := store.MarkClaimed(t.Context(), "scn-1", noClaim(), namespaceFence(t, f, foreignNs)); err == nil {
		t.Fatal("MarkClaimed with no claim under a foreign fence: nil error, want an error")
	}

	requireUnknownHomeDenial(
		t,
		f,
		foreignNs,
		unknownHomeDenial{subject: "unknown-runner", reason: "", object: "sweep:scn-1"},
		1,
	)
}

// TestSweepDenialStaleFenceInstallationScope proves that a denial that the
// fence of the sweep refuses as stale goes to the installation scope, with the
// namespace and the stale version.
func TestSweepDenialStaleFenceInstallationScope(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	store := newSweepStateStore(f.store.UnmanagedScans(), f.clock.Now, fixtureDenials(f))

	ns, scan, pool := seedSweepTarget(t, f)
	claim := claimOf(t, f, scan.ID, pool)
	stale := namespaceFence(t, f, ns)
	stale.FailoverVersion += 100

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, stale); err == nil {
		t.Fatal("MarkClaimed under a stale fence: nil error, want an error")
	}

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("installation entries: %v", err)
	}

	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.denied" || e.Object != "sweep:"+scan.ID {
			continue
		}

		found++

		want := fmt.Sprintf("namespace %s is stale at version %d", ns, stale.FailoverVersion)
		if e.Outcome != audit.OutcomeFailure || e.Subject != claim.Owner || !strings.Contains(e.Reason, want) {
			t.Fatalf("installation denial = %+v, want the failure outcome, subject %q and %q in the reason",
				*e, claim.Owner, want)
		}
	}

	if found != 1 {
		t.Fatalf("installation denial entries for the sweep = %d, want 1", found)
	}
}

// TestCheckSweepIDEmpty reaches the empty-ID guard of checkSweepID directly.
func TestCheckSweepIDEmpty(t *testing.T) {
	t.Parallel()

	if err := checkSweepID(""); !errors.Is(err, runner.ErrSweepState) {
		t.Fatalf("checkSweepID(\"\") = %v, want runner.ErrSweepState", err)
	}
}

func runCanceled(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)

	_, err := f.store.UnmanagedScans().AdvanceScan(t.Context(), unmanaged.ScanAdvance{
		Namespace: ns, ID: scan.ID, Event: unmanaged.ScanEventCancel,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, fence, stateEntry(ns))
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, fence); err == nil {
		t.Fatal("MarkClaimed on a canceled sweep: nil error, want an error")
	}

	requireDenial(t, f, ns, claim.Owner, 1)
}

// runDispatchBeforeClaim proves that the dispatch entry of a claimed sweep has
// a lower sequence than its claim entry: the audit log shows the moves in the
// order in which they happened.
func runDispatchBeforeClaim(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	claim := claimOf(t, f, scan.ID, pool)

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, namespaceFence(t, f, ns)); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	var dispatchSeq, claimSeq int64

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.state" {
			continue
		}

		if e.Reason == string(unmanaged.ScanEventDispatch) {
			dispatchSeq = e.Sequence
		}

		if e.Reason == string(unmanaged.ScanEventClaim) {
			claimSeq = e.Sequence
		}
	}

	if dispatchSeq == 0 || claimSeq == 0 || dispatchSeq >= claimSeq {
		t.Fatalf("dispatch sequence = %d, claim sequence = %d, want the dispatch entry first", dispatchSeq, claimSeq)
	}
}

// runReleaseCanceled proves that MarkReleased refuses a canceled sweep with
// runner.ErrSweepState, leaves its status as canceled and writes one denial.
func runReleaseCanceled(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	claim := claimOf(t, f, scan.ID, pool)
	advanceTo(t, f, ns, scan.ID, unmanaged.ScanEventCancel)

	err := store.MarkReleased(t.Context(), scan.ID, claim, namespaceFence(t, f, ns))
	if !errors.Is(err, runner.ErrSweepState) {
		t.Fatalf("MarkReleased on a canceled sweep = %v, want runner.ErrSweepState", err)
	}

	if got := scanStatus(t, f, ns, scan.ID); got != unmanaged.ScanCanceled {
		t.Fatalf("status after = %q, want canceled", got)
	}

	requireDenial(t, f, ns, claim.Owner, 1)
}

// runReleaseForeignFence proves that MarkReleased under a fence of another
// namespace is refused, and that the denial belongs to the namespace of the
// sweep and not to the foreign one.
func runReleaseForeignFence(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	claim := claimOf(t, f, scan.ID, pool)
	foreignNs := namespace.Name("other-" + ident.NewID("ns"))

	if _, err := f.svc.namespaces.Create(t.Context(), foreignNs); err != nil {
		t.Fatalf("create foreign namespace: %v", err)
	}

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, namespaceFence(t, f, ns)); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	err := store.MarkReleased(t.Context(), scan.ID, claim, namespaceFence(t, f, foreignNs))
	if !errors.Is(err, runner.ErrSweepState) {
		t.Fatalf("MarkReleased under a foreign fence = %v, want runner.ErrSweepState", err)
	}

	if got := scanStatus(t, f, ns, scan.ID); got != unmanaged.ScanRunning {
		t.Fatalf("status after = %q, want running", got)
	}

	requireDenial(t, f, ns, claim.Owner, 1)
	requireDenial(t, f, foreignNs, claim.Owner, 0)
}

func runUnknown(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, _, _ := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)

	if err := store.MarkClaimed(t.Context(), "scn-missing", noClaim(), fence); err == nil {
		t.Fatal("MarkClaimed on a missing sweep: nil error, want an error")
	}

	requireUnknownHomeDenial(
		t,
		f,
		ns,
		unknownHomeDenial{subject: "unknown-runner", reason: "", object: "sweep:scn-missing"},
		1,
	)
}

// advanceTo applies the events to the sweep, so that it reaches the status that
// the last event gives.
func advanceTo(t *testing.T, f sweepFixture, ns namespace.Name, id string, events ...unmanaged.ScanEvent) {
	t.Helper()

	fence := namespaceFence(t, f, ns)

	for _, ev := range events {
		_, err := f.store.UnmanagedScans().AdvanceScan(t.Context(), unmanaged.ScanAdvance{
			Namespace: ns, ID: id, Event: ev,
			Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		}, fence, stateEntry(ns))
		if err != nil {
			t.Fatalf("advance %q: %v", ev, err)
		}
	}
}

// runStatusTakesNoClaim returns a case that brings a sweep to want with the
// events, and proves that MarkClaimed refuses it with runner.ErrSweepState,
// leaves its status as it was and writes one denial entry.
func runStatusTakesNoClaim(want unmanaged.ScanStatus, events ...unmanaged.ScanEvent) func(
	t *testing.T, f sweepFixture, store *sweepStateStore,
) {
	return func(t *testing.T, f sweepFixture, store *sweepStateStore) {
		t.Helper()

		ns, scan, pool := seedSweepTarget(t, f)
		claim := claimOf(t, f, scan.ID, pool)
		advanceTo(t, f, ns, scan.ID, events...)

		if got := scanStatus(t, f, ns, scan.ID); got != want {
			t.Fatalf("status before = %q, want %q", got, want)
		}

		err := store.MarkClaimed(t.Context(), scan.ID, claim, namespaceFence(t, f, ns))
		if !errors.Is(err, runner.ErrSweepState) {
			t.Fatalf("MarkClaimed on a %s sweep = %v, want runner.ErrSweepState", want, err)
		}

		if got := scanStatus(t, f, ns, scan.ID); got != want {
			t.Fatalf("status after = %q, want %q", got, want)
		}

		requireDenial(t, f, ns, claim.Owner, 1)
	}
}

// runTakeover proves that a running sweep whose claim lapsed is claimed again
// by another runner, and stays running.
func runTakeover(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	taker := claim
	taker.Owner = "runner-2"
	taker.Token++

	if err := store.MarkClaimed(t.Context(), scan.ID, taker, fence); err != nil {
		t.Fatalf("MarkClaimed by the taker: %v", err)
	}

	if got := scanStatus(t, f, ns, scan.ID); got != unmanaged.ScanRunning {
		t.Fatalf("status = %q, want running", got)
	}

	requireDenial(t, f, ns, "", 0)
}

// TestSweepState is the hostile table of the sweep state store over the
// built-in store: each status of the sweep, an empty ID, an ID with CR and LF,
// and a fence of another namespace.
func TestSweepState(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	store := newSweepStateStore(f.store.UnmanagedScans(), f.clock.Now, fixtureDenials(f))

	dispatch, claim := unmanaged.ScanEventDispatch, unmanaged.ScanEventClaim
	uploaded, matched := unmanaged.ScanEventUploaded, unmanaged.ScanEventMatched
	fail, expire := unmanaged.ScanEventFail, unmanaged.ScanEventExpire

	cases := []sweepStateCase{
		{"a running sweep with a lapsed claim is taken over", runTakeover},
		{"a matching sweep takes no claim event", runStatusTakesNoClaim(
			unmanaged.ScanMatching, dispatch, claim, uploaded,
		)},
		{"a succeeded sweep takes no claim event", runStatusTakesNoClaim(
			unmanaged.ScanSucceeded, dispatch, claim, uploaded, matched,
		)},
		{"a failed sweep takes no claim event", runStatusTakesNoClaim(unmanaged.ScanFailed, dispatch, claim, fail)},
		{"an expired sweep takes no claim event", runStatusTakesNoClaim(unmanaged.ScanExpired, expire)},
		{"a queued sweep is dispatched then claimed", runQueuedClaimed},
		{"a dispatched sweep is claimed", runDispatchedClaimed},
		{"the state entry names the token of the claim", runStateEntryNamesToken},
		{"a running sweep is released to dispatched", runRunningReleased},
		{"an empty ID is refused", runEmptyID},
		{"an ID with CR and LF is refused", runCRLFID},
		{"an ID with CR and LF is refused on release", runReleaseCRLFID},
		{"a fence of another namespace is refused", runForeignFence},
		{"a canceled sweep takes no claim event", runCanceled},
		{"an unknown sweep is refused", runUnknown},
		{"the dispatch entry comes before the claim entry", runDispatchBeforeClaim},
		{"a canceled sweep takes no release event", runReleaseCanceled},
		{"a release under a fence of another namespace is refused", runReleaseForeignFence},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, f, store)
		})
	}
}
