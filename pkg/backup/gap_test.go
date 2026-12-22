package backup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errGap is the error of a database that cannot be reached, as a store
// returns it.
var errGap = fmt.Errorf("dial the database: %w", namespace.ErrUnreachable)

// errAppend is an error of an audit append that counts as a failure.
var errAppend = errors.New("append refused")

// gapExporter answers errGap for its first calls, then exports.
type gapExporter struct {
	stubExporter

	gaps atomic.Int32
}

func (g *gapExporter) ExportPortable(
	ctx context.Context, sink backup.PortableSink,
) (backup.Summary, []backup.PortableFile, error) {
	if g.gaps.Add(-1) >= 0 {
		return backup.Summary{}, nil, errGap
	}

	return g.stubExporter.ExportPortable(ctx, sink)
}

// TestBackupWaitsOutADatabaseGap proves that a write step that cannot reach the
// database leaves the row running and counts no failure, for more attempts than
// the runner allows, and that the backup succeeds after the gap.
func TestBackupWaitsOutADatabaseGap(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		setup := newDurableSetup()
		id := backup.ID("bkp-gap-step")
		exporter := &gapExporter{
			sum: testSummary(), data: tableData, err: nil, gaps: atomic.Int32{},
		}
		exporter.gaps.Store(durable.DefaultMaxAttempts + 1)

		row, err := setup.service(t, exporter, setup.reg.ops, time.Minute, "").Run(t.Context(), id)
		if err != nil || row.State != backup.StateSucceeded {
			t.Fatalf("backup through a gap = %+v, %v, want succeeded", row, err)
		}

		op, ok := findOperation(t, setup.reg.ops, id)
		if !ok || op.Failures != 0 || op.Attempt != durable.DefaultMaxAttempts+2 {
			t.Fatalf("operation = %+v, %v, want no failure in %d attempts", op, ok, durable.DefaultMaxAttempts+2)
		}
	})
}

// TestRestoreWaitsOutADatabaseGap proves that a restore whose write cannot
// reach the database defers on each attempt, and never ends on the write that
// did not land: not the audit append after the swap, and not the end write of a
// restore that failed.
func TestRestoreWaitsOutADatabaseGap(t *testing.T) {
	t.Parallel()

	cases := []restoreGap{
		{
			name: "audit append after the swap",
			prep: func(*restoreServiceLive) {},
			set:  func(live *restoreServiceLive, gap error) { live.dev.appendErr = gap },
			fail: 0,
			want: backup.RestoreSucceeded,
		},
		{
			name: "audit append on the last attempt",
			prep: func(live *restoreServiceLive) { live.dev.appendErr = errAppend },
			set:  func(live *restoreServiceLive, gap error) { live.dev.appendErr = gap },
			fail: durable.DefaultMaxAttempts - 1,
			want: backup.RestoreSucceeded,
		},
		{
			name: "end write of a failed restore",
			prep: func(live *restoreServiceLive) { live.applyErr = backup.ErrCorrupt },
			set:  func(live *restoreServiceLive, gap error) { live.dev.finishErr = gap },
			fail: 0,
			want: backup.RestoreFailed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			restoreThroughGap(t, tc)
		})
	}
}

// restoreGap is one case of a restore through a database gap.
type restoreGap struct {
	name string
	// prep changes the live store before the first attempt.
	prep func(live *restoreServiceLive)
	// set makes one write return gap.
	set func(live *restoreServiceLive, gap error)
	// fail is the number of counted failures before the gap.
	fail int
	want backup.RestoreState
}

// restoreThroughGap runs the restore of tc for more attempts than the runner
// allows in the gap, then one attempt after the gap.
func restoreThroughGap(t *testing.T, tc restoreGap) {
	t.Helper()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	tc.prep(setup.live)

	failRestoreTicks(t, setup, tc.fail)
	tc.set(setup.live, errGap)

	for attempt := range durable.DefaultMaxAttempts + 1 {
		if err := runRestoreTick(t.Context(), t, setup); !errors.Is(err, durable.ErrDeferred) {
			t.Fatalf("attempt %d in the gap = %v, want ErrDeferred", attempt+1, err)
		}
	}

	op, err := setup.live.ops.Get(t.Context(), operationIDOf(t.Context(), t, setup, id))
	if err != nil || op.State.Terminal() || op.Failures != tc.fail {
		t.Fatalf("operation in the gap = %+v, %v, want an open operation with %d failures", op, err, tc.fail)
	}

	tc.set(setup.live, nil)

	if err = runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("attempt after the gap: %v", err)
	}

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != tc.want {
		t.Fatalf("restore after the gap = %q (%s), %v, want %q", row.State, row.Error, err, tc.want)
	}

	if row.DevReport != nil && slices.Contains(row.DevReport.Warnings, backup.WarnAuditAppendFailed) {
		t.Fatalf("report after the gap = %+v, want no lost audit entry", row.DevReport)
	}
}

// failRestoreTicks runs n attempts that each count one failure.
func failRestoreTicks(t *testing.T, setup *restoreServiceSetup, n int) {
	t.Helper()

	for attempt := range n {
		if err := runRestoreTick(t.Context(), t, setup); err != nil {
			t.Fatalf("attempt %d before the gap: %v", attempt+1, err)
		}
	}
}
