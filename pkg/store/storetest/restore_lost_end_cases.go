package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

// restoreLostEndCases are the cases of a restore that swapped and whose worker
// could not say so at its end: it stopped, a write failed, or the answer of the
// swap was lost. No row and no audit entry may say that the live data stayed as
// it was.
func restoreLostEndCases() []restoreCase {
	return []restoreCase{
		{name: "a holder that stops in each try after the swap says that the database is restored", test: testStopsAfterSwap},
		{name: "a lost end write after the swap says that the database is restored", test: testLostEndAfterSwap},
		{
			name: "a lost answer of the swap in the last try says that the database is restored",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testLostSwapAnswer(t, newStore, false)
			},
		},
		{
			name: "a lost answer of the swap and a failed read say that the state is not known",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testLostSwapAnswer(t, newStore, true)
			},
		},
	}
}

// errLostAnswer is the error of a database whose answer is lost.
var errLostAnswer = errors.New("the answer of the database is lost")

// lossyLive is the live store of a worker that loses answers of the database.
type lossyLive struct {
	restoreWorkerStore

	audit interface {
		AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
	}
	// finishes and checks count the calls that fail before they write.
	finishes atomic.Int32
	checks   atomic.Int32
	// swap says that a swap commits and gives an error.
	swap atomic.Bool
}

func newLossyLive(t *testing.T, r *workerRig) *lossyLive {
	t.Helper()

	log, ok := r.st.(interface {
		AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
	})
	if !ok {
		t.Fatal("the store has no AppendServer")
	}

	return &lossyLive{
		restoreWorkerStore: r.st, audit: log, finishes: atomic.Int32{}, checks: atomic.Int32{}, swap: atomic.Bool{},
	}
}

// AppendServer appends e to the audit log of the store.
func (l *lossyLive) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	out, err := l.audit.AppendServer(ctx, e)
	if err != nil {
		return out, fmt.Errorf("append: %w", err)
	}

	return out, nil
}

// FinishRestore implements backup.RestoreOperations.
func (l *lossyLive) FinishRestore(
	ctx context.Context, f durable.StepFence, end backup.RestoreEnd,
) (backup.RestoreRecord, error) {
	if l.finishes.Add(-1) >= 0 {
		return backup.RestoreRecord{}, errLostAnswer
	}

	row, err := l.restoreWorkerStore.FinishRestore(ctx, f, end)
	if err != nil {
		return row, fmt.Errorf("finish: %w", err)
	}

	return row, nil
}

// CheckBinaryMinimum fails the check step while checks is above zero, so that
// the swap runs in the last try.
func (l *lossyLive) CheckBinaryMinimum(ctx context.Context) error {
	if l.checks.Add(-1) >= 0 {
		return errLostAnswer
	}

	if err := l.restoreWorkerStore.CheckBinaryMinimum(ctx); err != nil {
		return fmt.Errorf("check: %w", err)
	}

	return nil
}

// ApplyRestoreArea implements backup.RestoreStaging.
func (l *lossyLive) ApplyRestoreArea(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, d backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	out, err := l.restoreWorkerStore.ApplyRestoreArea(ctx, f, a, d)
	if err != nil {
		return out, fmt.Errorf("swap: %w", err)
	}

	if l.swap.Load() {
		return out, errLostAnswer
	}

	return out, nil
}

// noReadOps is a durable store whose Get fails.
type noReadOps struct {
	*stepGate
}

// Get implements durable.Store.
func (noReadOps) Get(context.Context, durable.ID) (durable.Operation, error) {
	return durable.Operation{}, errLostAnswer
}

// mustSayRestored proves that row failed, that the data of the backup is live,
// that the text says so with the backup from before the restore, and that no
// audit entry says that the live data did not change.
func (r *workerRig) mustSayRestored(t *testing.T, row backup.RestoreRecord, start string) {
	t.Helper()

	if row.State != backup.RestoreFailed {
		t.Fatalf("restore = %q, want failed", row.State)
	}

	if r.hasLater(t) {
		t.Fatal("the live data is the one from before the restore, want the data of the backup")
	}

	if row.PreBackupID == "" || !strings.HasPrefix(row.Error, start) || !strings.Contains(row.Error, restorePre(row)) {
		t.Errorf("restore error = %q, want the start %q and the command %q", row.Error, start, restorePre(row))
	}

	of := "restore " + row.ID.String() + " of backup " + r.backupID.String()
	if n := r.restoreEntries(t, of+" failed before the swap"); n != 0 {
		t.Errorf("audit entries that say that the live data did not change = %d, want 0", n)
	}

	if n := r.restoreEntries(t, of+" failed "); n != 1 {
		t.Errorf("audit entries of the failure = %d, want 1", n)
	}
}

// testStopsAfterSwap stops each holder in the after-apply step until the
// operation ends failed with no end write.
//
// Removal test: remove the check of the swap record from EndedRestoreText.
func testStopsAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	const tries = 40

	r := newWorkerRig(t, newStore)
	first := r.service(
		t,
		workerService{owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)
	id := r.start(t, first, false, false)

	for i := 0; i < tries && !r.opOf(t, id).State.Terminal(); i++ {
		gate := newStepGate(t, r, backup.RestoreStepAfterApply, gateNone)
		holder := r.service(t, workerService{
			owner: fmt.Sprintf("instance-%d", i), ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0,
			afterApply: func(ctx context.Context) error {
				gate.crash(ctx)

				return durable.ErrClaimLost
			},
		})

		if err := holder.RunOnce(t.Context()); err != nil && !errors.Is(err, durable.ErrClaimLost) {
			t.Logf("holder %d: %v", i, err)
		}
	}

	r.mustSayRestored(t, r.driveToEnd(t, first, id), "restore stopped with no end: "+backup.AfterSwapText+": ")
}

// testLostEndAfterSwap fails the end write of a restore that failed after its
// swap one time.
//
// Removal test: remove the check of the swap record from EndedRestoreText.
func testLostEndAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	live := newLossyLive(t, r)
	live.finishes.Store(1)

	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: live, maint: nil, blobs: nil, lockWait: 0,
		afterApply: func(context.Context) error { return errHookFailed },
	})

	r.mustSayRestored(
		t, r.driveToEnd(t, a, r.start(t, a, false, false)), "restore stopped with no end: "+backup.AfterSwapText+": ",
	)
}

// testLostSwapAnswer commits the swap of the last try and gives an error. With
// noRead, the read of the operation after it fails too.
//
// Removal test: remove the read of the operation from readSwap, or give
// swapNotDone for a read that fails.
func testLostSwapAnswer(t *testing.T, newStore RestoreFactory, noRead bool) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	live := newLossyLive(t, r)
	live.checks.Store(durable.DefaultMaxAttempts - 1)
	live.swap.Store(true)

	want := backup.AfterSwapText

	var ops durable.Store
	if noRead {
		ops, want = noReadOps{stepGate: newStepGate(t, r, "", gateNone)}, backup.UnknownSwapText
	}

	a := r.service(
		t,
		workerService{owner: "instance-a", ops: ops, live: live, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	r.mustSayRestored(t, r.driveToEnd(t, a, r.start(t, a, false, false)), "restore failed: "+want+": ")
}
