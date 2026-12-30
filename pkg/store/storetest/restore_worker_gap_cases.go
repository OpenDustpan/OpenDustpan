package storetest

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// restoreGapCases are the worker cases of a restore that fails after its swap
// while the database cannot be reached.
func restoreGapCases() []restoreCase {
	return []restoreCase{
		{
			name: "a failure after the swap stays a failure when its end write does not reach the database",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()

				testFailureInGap(t, newStore, gapBeforeEnd)
			},
		},
		{
			name: "a failure after the swap stays a failure when the answer of its end write is lost",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()

				testFailureInGap(t, newStore, gapAfterEnd)
			},
		},
	}
}

// endGap says where the gap meets the end write of a restore.
type endGap int

const (
	// gapBeforeEnd stops the end write before it reaches the store.
	gapBeforeEnd endGap = iota + 1
	// gapAfterEnd loses the answer of an end write that committed.
	gapAfterEnd
)

// gapLive is a live store whose first end write meets a database gap.
type gapLive struct {
	backup.RestoreLive

	at  endGap
	met *atomic.Bool
}

// FinishRestore implements backup.RestoreOperations.
func (g gapLive) FinishRestore(
	ctx context.Context, f durable.StepFence, end backup.RestoreEnd,
) (backup.RestoreRecord, error) {
	first := g.met.CompareAndSwap(false, true)

	if first && g.at == gapBeforeEnd {
		return backup.RestoreRecord{}, fmt.Errorf("begin the end write: %w", namespace.ErrUnreachable)
	}

	row, err := g.RestoreLive.FinishRestore(ctx, f, end)
	if err != nil {
		return backup.RestoreRecord{}, fmt.Errorf("finish restore: %w", err)
	}

	if first {
		return backup.RestoreRecord{}, fmt.Errorf("read the answer of the commit: %w", namespace.ErrUnreachable)
	}

	return row, nil
}

func testFailureInGap(t *testing.T, newStore RestoreFactory, at endGap) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: gapLive{RestoreLive: r.st, at: at, met: &atomic.Bool{}}, maint: nil,
		blobs: nil, lockWait: 0, afterApply: func(context.Context) error { return backup.ErrCorrupt },
	})

	id := r.start(t, a, false, false)

	row := r.driveToEnd(t, a, id)
	if op := r.opOf(t, id); row.State != backup.RestoreFailed || op.State != durable.StateFailed {
		t.Fatalf("restore = %q and its operation = %q, want both failed", row.State, op.State)
	}

	// The end and its audit entry are one write, so a gap repeats neither.
	if n := r.restoreEntries(t, "restore "+id.String()+" of backup "); n != 1 {
		t.Fatalf("audit entries of restore %s = %d, want 1", id, n)
	}

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}
