package audittest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// withdrawn returns rec after an instance withdrew its wait.
func withdrawn(rec audit.ChainRecord) audit.ChainRecord {
	rec.Pending, rec.MigratingAt = false, time.Time{}

	return rec
}

// approval is one approval of the change that waited in a record.
type approval struct {
	approver ChainApprover
	change   audit.ChainChange
	started  audit.ChainChange
}

func (a approval) run(t *testing.T) error {
	t.Helper()

	entry := audit.ChainSetEntry(approvalCaller(), a.change)

	_, err := a.approver.ApproveChainChange(t.Context(), entry, a.started, approvalFixed(t, a.change), approvalRetryKey)

	return err
}

// waitingApproval stores a waiting change to off in s. It returns the record, and
// the approval of the change that a person decided from it.
func waitingApproval(t *testing.T, s ChainStore) (audit.ChainRecord, approval) {
	t.Helper()

	approver, _, _ := approvalPorts(t, s)
	saveApprovalWait(t, s)

	rec := chainRecordOf(t, s)

	return rec, approval{
		approver: approver, started: audit.ChangeOf(rec),
		change: audit.ChainChange{At: now().Add(chainStep), By: "alice", To: audit.ChainStateOff},
	}
}

// chainRecordOf returns the chain record of s.
func chainRecordOf(t *testing.T, s ChainStore) audit.ChainRecord {
	t.Helper()

	rec, err := s.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("read the chain record: %v", err)
	}

	return rec
}

// wantApprovals checks that s holds want approval entries and want migration
// operations.
func wantApprovals(t *testing.T, s ChainStore, want int) {
	t.Helper()

	_, _, ops := approvalPorts(t, s)

	entries, started := approvalEntryCount(t, s), approvalOperationCount(t, ops)
	if entries != want || started != want {
		t.Errorf("%d approval entries and %d migration operations, want %d of each", entries, started, want)
	}
}

// testChainWithdrawThenApprove approves a change that an instance withdrew after
// the person decided. The approval must say so, and must start nothing.
func testChainWithdrawThenApprove(t *testing.T, ts ChainTestStore) {
	t.Helper()

	rec, a := waitingApproval(t, ts.Store)

	if err := ts.Store.SwapChainRecord(t.Context(), rec, withdrawn(rec)); err != nil {
		t.Fatalf("withdraw: %v", err)
	}

	if err := a.run(t); !errors.Is(err, audit.ErrNoChainChange) {
		t.Errorf("approve a withdrawn change: %v, want ErrNoChainChange", err)
	}

	if got := chainRecordOf(t, ts.Store); got != withdrawn(rec) {
		t.Errorf("record = %+v, want the withdrawn one", got)
	}

	wantApprovals(t, ts.Store, 0)
}

// testChainApproveThenWithdraw withdraws a change from a record that an instance
// read before the approval. The withdrawal must lose.
func testChainApproveThenWithdraw(t *testing.T, ts ChainTestStore) {
	t.Helper()

	rec, a := waitingApproval(t, ts.Store)

	if err := a.run(t); err != nil {
		t.Fatalf("approve: %v", err)
	}

	err := ts.Store.SwapChainRecord(t.Context(), rec, withdrawn(rec))
	if !errors.Is(err, audit.ErrChainRecordChanged) {
		t.Errorf("withdraw an approved change: %v, want ErrChainRecordChanged", err)
	}

	want := rec
	want.MigratingAt = a.change.At

	if got := chainRecordOf(t, ts.Store); got != want {
		t.Errorf("record = %+v, want the wait with the time of the approval %+v", got, want)
	}

	wantApprovals(t, ts.Store, 1)
}

// testChainApproveWithdrawRace runs an approval and a withdrawal at the same
// time. Exactly one of them wins, and the store says only what happened.
func testChainApproveWithdrawRace(t *testing.T, ts ChainTestStore) {
	t.Helper()

	rec, a := waitingApproval(t, ts.Store)

	var (
		wg                      sync.WaitGroup
		approveErr, withdrawErr error
	)

	start := make(chan struct{})

	wg.Go(func() {
		<-start

		approveErr = a.run(t)
	})
	wg.Go(func() {
		<-start

		withdrawErr = ts.Store.SwapChainRecord(t.Context(), rec, withdrawn(rec))
	})

	close(start)
	wg.Wait()

	switch {
	case approveErr == nil && errors.Is(withdrawErr, audit.ErrChainRecordChanged):
		wantApprovals(t, ts.Store, 1)
	case withdrawErr == nil && errors.Is(approveErr, audit.ErrNoChainChange):
		wantApprovals(t, ts.Store, 0)
	default:
		t.Fatalf("approval: %v, withdrawal: %v, want one winner", approveErr, withdrawErr)
	}
}

// testChainApproveOldDecision approves a wait that came after another change
// ended. The person decided from the record before that change, so the approval
// starts nothing.
func testChainApproveOldDecision(t *testing.T, ts ChainTestStore) {
	t.Helper()

	_, a := waitingApproval(t, ts.Store)

	later := chainRecordOf(t, ts.Store)
	later.ChangedAt, later.ChangedBy = now().Add(chainStep), "bob"

	if err := StoreRecord(t.Context(), ts.Store, later); err != nil {
		t.Fatalf("store the later change: %v", err)
	}

	if err := a.run(t); !errors.Is(err, audit.ErrChainRecordChanged) {
		t.Errorf("approve from an old decision: %v, want ErrChainRecordChanged", err)
	}

	if got := chainRecordOf(t, ts.Store); got != later {
		t.Errorf("record = %+v, want the later one %+v", got, later)
	}

	wantApprovals(t, ts.Store, 0)
}

// testChainMigrateWithoutApprovalTime runs a migration on a wait without the time
// of an approval, as a server of an earlier version left it. It must change
// nothing, and a new approval must then work.
func testChainMigrateWithoutApprovalTime(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)

	rec, a := waitingApproval(t, ts.Store)
	fences := []namespace.Fence{tl.ns.Fence(), audit.ServerFence()}

	err := audit.MigrateChain(t.Context(), ts.Store, fences, a.change, a.started)
	if !errors.Is(err, audit.ErrChainRecordChanged) {
		t.Errorf("migrate with no time of an approval: %v, want ErrChainRecordChanged", err)
	}

	if got := chainRecordOf(t, ts.Store); got != rec || len(listScope(t, ts.Store, tl.ns.Name)) != 1 {
		t.Errorf("record = %+v, want %+v and no new entry", got, rec)
	}

	if err = a.run(t); err != nil {
		t.Fatalf("approve again: %v", err)
	}

	if err = audit.MigrateChain(t.Context(), ts.Store, fences, a.change, a.started); err != nil {
		t.Fatalf("migrate after the approval: %v", err)
	}

	if got := chainRecordOf(t, ts.Store); got.State != audit.ChainStateOff || got.Pending || !got.MigratingAt.IsZero() {
		t.Errorf("record = %+v, want off with no wait", got)
	}
}

// stoppingStore runs other before call number stopAt of a migration, as another
// instance does while the worker is stopped there.
type stoppingStore struct {
	audit.ChainStore

	stopAt, calls int
	other         func()
}

func (s *stoppingStore) ChainRecord(ctx context.Context) (audit.ChainRecord, error) {
	s.step()

	return s.ChainStore.ChainRecord(ctx)
}

func (s *stoppingStore) SwapChainRecord(ctx context.Context, old, next audit.ChainRecord) error {
	s.step()

	return s.ChainStore.SwapChainRecord(ctx, old, next)
}

func (s *stoppingStore) StartChain(ctx context.Context, fence namespace.Fence, e audit.Entry) (bool, error) {
	s.step()

	return s.ChainStore.StartChain(ctx, fence, e)
}

func (s *stoppingStore) EndChain(ctx context.Context, fence namespace.Fence, e audit.Entry) (bool, error) {
	s.step()

	return s.ChainStore.EndChain(ctx, fence, e)
}

func (s *stoppingStore) step() {
	s.calls++

	if s.calls == s.stopAt {
		s.other()
	}
}

// minStopPoints is the count of the calls of a migration of two scopes to off: a
// read and a marker for each scope, then a read and a write of the record.
const minStopPoints = 6

// testChainWithdrawnWhileStopped stops the worker of an approved migration before
// each of its calls. An instance withdraws the wait there, and in half of the
// cases another instance then waits again. The worker must not change the record.
func testChainWithdrawnWhileStopped(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)

	for _, to := range []audit.ChainState{audit.ChainStateOff, audit.ChainStateOn} {
		for _, waitsAgain := range []bool{false, true} {
			stops := 0
			for tl.stopAndWithdraw(to, stops+1, waitsAgain) {
				stops++
			}

			if stops < minStopPoints {
				t.Errorf("to %s: %d stop points, want at least %d", to, stops, minStopPoints)
			}
		}
	}
}

// stopAndWithdraw runs one case of testChainWithdrawnWhileStopped, and reports
// whether the migration has a call number stopAt.
func (tl *timeline) stopAndWithdraw(to audit.ChainState, stopAt int, waitsAgain bool) bool {
	tl.t.Helper()

	opposite := audit.ChainStateOn
	if to == audit.ChainStateOn {
		opposite = audit.ChainStateOff
	}

	tl.migrate(opposite)

	started := audit.ChangeOf(tl.record())
	change := audit.ChainChange{At: tl.tick(), By: "alice", To: to}
	tl.approve(change)

	var want audit.ChainRecord

	stopped := &stoppingStore{ChainStore: tl.s, stopAt: stopAt, calls: 0, other: func() {
		want = withdrawn(tl.record())
		want.Pending = waitsAgain

		if err := StoreRecord(tl.t.Context(), tl.s, want); err != nil {
			tl.t.Fatalf("withdraw: %v", err)
		}
	}}

	err := audit.MigrateChain(
		tl.t.Context(), stopped, []namespace.Fence{tl.ns.Fence(), audit.ServerFence()}, change, started,
	)
	if stopped.calls < stopAt {
		if err != nil {
			tl.t.Fatalf("migrate with no stop: %v", err)
		}

		return false
	}

	name := fmt.Sprintf("to %s, stop %d, waits again %v", to, stopAt, waitsAgain)

	// A change to on stores its state first, so a withdrawal after that finds a
	// change that ended.
	if ended := want.State == to; ended != (err == nil) || !ended && !errors.Is(err, audit.ErrChainRecordChanged) {
		tl.t.Errorf("%s: err = %v, want ErrChainRecordChanged, or nil for a change that ended", name, err)
	}

	if got := tl.record(); got != want {
		tl.t.Errorf("%s: record = %+v, want %+v", name, got, want)
	}

	return true
}

// approve marks the record of the store as the approval of change does.
func (tl *timeline) approve(change audit.ChainChange) {
	tl.t.Helper()

	if err := ApproveRecord(tl.t.Context(), tl.s, change); err != nil {
		tl.t.Fatalf("approve: %v", err)
	}
}
