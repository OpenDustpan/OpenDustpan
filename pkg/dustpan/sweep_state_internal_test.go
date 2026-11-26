package dustpan

import (
	"context"
	"errors"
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
	}

	err = f.store.UnmanagedScans().CreateTarget(ctx, target, fence, stateEntry(name))
	if err != nil {
		t.Fatalf("create target: %v", err)
	}

	scan, err := f.store.UnmanagedScans().StartScan(ctx, unmanaged.Scan{
		CreatedAt: now, EndedAt: time.Time{}, ID: "", Namespace: name, Target: "aws",
		Kind: unmanaged.ScanCloud, Status: "", StartedBy: "", Reason: "", Scopes: nil,
		Counts: zeroCounts(),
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
}

// countStateRecords counts the state records of the sweep id and checks that
// each one names the runner and the operation of the claim.
func countStateRecords(
	t *testing.T, f sweepFixture, ns namespace.Name, id string, claim durable.Claim,
) int {
	t.Helper()

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	n := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != "runner.sweep.state" || e.Object != "sweep:"+id {
			continue
		}

		n++

		if e.Subject != claim.Owner || e.JobID != string(claim.Operation) {
			t.Fatalf("record names %q and %q, want %q and %q",
				e.Subject, e.JobID, claim.Owner, claim.Operation)
		}
	}

	return n
}

// runMovesAreRecorded reads the audit log after dispatch, claim and release,
// and expects one record for each move, with the runner and the operation.
func runMovesAreRecorded(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)

	countMoves := func() int { return countStateRecords(t, f, ns, scan.ID, claim) }

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkClaimed: %v", err)
	}

	// A queued sweep takes two moves: dispatch, then claim.
	if got := countMoves(); got != 2 {
		t.Fatalf("records after claim = %d, want 2", got)
	}

	if err := store.MarkReleased(t.Context(), scan.ID, claim, fence); err != nil {
		t.Fatalf("MarkReleased: %v", err)
	}

	if got := countMoves(); got != 3 {
		t.Fatalf("records after release = %d, want 3", got)
	}
}

// errRecordFailed is the forced error of failingRecordScans.
var errRecordFailed = errors.New("forced record failure")

// failingRecordScans is the sweep store of the fixture with a move that fails
// as a failed append of its entry does: the move returns an error and the
// sweep does not move. Each other method reaches the sweep store.
type failingRecordScans struct {
	unmanaged.ScanStore
}

func (failingRecordScans) AdvanceScanRecorded(
	context.Context, unmanaged.ScanAdvance, namespace.Fence, audit.Entry,
) (unmanaged.Scan, error) {
	return unmanaged.Scan{}, errRecordFailed
}

// runFailedRecordKeepsState makes the record of the move fail. The state store
// returns the error and has no second write that moves the sweep, so the sweep
// stays queued with no record. The sweep store conformance suite proves that a
// failed append rolls back the move in the SQL adapters.
func runFailedRecordKeepsState(t *testing.T, f sweepFixture, _ *sweepStateStore) {
	t.Helper()

	ns, scan, pool := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)
	claim := claimOf(t, f, scan.ID, pool)
	failing := newSweepStateStore(failingRecordScans{ScanStore: f.store.UnmanagedScans()}, f.clock.Now)

	err := failing.MarkClaimed(t.Context(), scan.ID, claim, fence)
	if !errors.Is(err, errRecordFailed) {
		t.Fatalf("MarkClaimed with a failed record: %v, want %v", err, errRecordFailed)
	}

	if got := scanStatus(t, f, ns, scan.ID); got != unmanaged.ScanQueued {
		t.Fatalf("status after a failed record = %q, want queued", got)
	}

	if got := countStateRecords(t, f, ns, scan.ID, claim); got != 0 {
		t.Fatalf("records after a failed record = %d, want 0", got)
	}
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
}

func runCRLFID(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, _, _ := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)

	if err := store.MarkClaimed(t.Context(), "scn\r\nx", noClaim(), fence); err == nil {
		t.Fatal("MarkClaimed with CR and LF: nil error, want an error")
	}
}

func runForeignFence(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	_, scan, pool := seedSweepTarget(t, f)
	claim := claimOf(t, f, scan.ID, pool)
	foreign := namespace.Fence{Namespace: "other", FailoverVersion: 1}

	if err := store.MarkClaimed(t.Context(), scan.ID, claim, foreign); err == nil {
		t.Fatal("MarkClaimed under a foreign fence: nil error, want an error")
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
}

func runUnknown(t *testing.T, f sweepFixture, store *sweepStateStore) {
	t.Helper()

	ns, _, _ := seedSweepTarget(t, f)
	fence := namespaceFence(t, f, ns)

	if err := store.MarkClaimed(t.Context(), "scn-missing", noClaim(), fence); err == nil {
		t.Fatal("MarkClaimed on a missing sweep: nil error, want an error")
	}
}

// TestSweepState is the hostile table of the sweep state store over the
// built-in store: each status of the sweep, an empty ID, an ID with CR and LF,
// and a fence of another namespace.
func TestSweepState(t *testing.T) {
	t.Parallel()

	f := newSweepFixture(t)
	store := newSweepStateStore(f.store.UnmanagedScans(), f.clock.Now)

	cases := []sweepStateCase{
		{"each state move writes an audit record", runMovesAreRecorded},
		{"a failed record leaves the sweep where it was", runFailedRecordKeepsState},
		{"a queued sweep is dispatched then claimed", runQueuedClaimed},
		{"a running sweep is released to dispatched", runRunningReleased},
		{"an empty ID is refused", runEmptyID},
		{"an ID with CR and LF is refused", runCRLFID},
		{"a fence of another namespace is refused", runForeignFence},
		{"a canceled sweep takes no claim event", runCanceled},
		{"an unknown sweep is refused", runUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, f, store)
		})
	}
}
