package backup_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// swapRollbackAudit is the count of the audit entries of the first swap
// rollback and of the limit.
type swapRollbackAudit struct {
	first int
	limit int
}

// swapRollbackAuditOf counts the audit entries of the first swap rollback and
// of the limit.
func swapRollbackAuditOf(setup *restoreServiceSetup) swapRollbackAudit {
	got := swapRollbackAudit{first: 0, limit: 0}

	appends := setup.live.devSnapshot().appends

	for i := range appends {
		switch object := appends[i].Object; {
		case strings.Contains(object, "swap rolled back and did not change the live data"):
			got.first++
		case strings.Contains(object, "swap rolled back 3 times"):
			got.limit++
		default:
		}
	}

	return got
}

// runSwapRollbacks starts a restore whose swap fails with cause before its
// change in each try up to fails, and runs it until it ends or ticks run out. It
// returns the stored row and the count of swap tries.
func runSwapRollbacks(t *testing.T, fails int, cause error) (backup.RestoreRecord, int, swapRollbackAudit) {
	t.Helper()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	ctx := t.Context()

	setup.live.swapHook = func(attempt int) error {
		if attempt <= fails {
			return cause
		}

		return nil
	}

	if err := setup.service.Start(ctx, id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	const maxTicks = 20

	for range maxTicks {
		row, err := setup.live.GetRestore(ctx, id)
		if err != nil {
			t.Fatalf("read restore: %v", err)
		}

		if row.State == backup.RestoreFailed || row.State == backup.RestoreSucceeded {
			break
		}

		// A tick that fails is a swap that rolled back: the state of the row
		// is the result.
		if err := runRestoreTick(ctx, t, setup); err != nil {
			t.Logf("tick: %v", err)
		}
	}

	row, err := setup.live.GetRestore(ctx, id)
	if err != nil {
		t.Fatalf("read restore: %v", err)
	}

	setup.live.mu.Lock()
	tries := setup.live.swapAttempts
	setup.live.mu.Unlock()

	return row, tries, swapRollbackAuditOf(setup)
}

// TestRestoreSwapStopsAtRollbackLimit proves the bound of the swap tries: a
// swap that rolls back in each try ends the restore failed after
// MaxSwapRollbacks tries, with the stored reason and the audit entries of
// the first rollback and of the limit. The live data stays: no swap applied.
func TestRestoreSwapStopsAtRollbackLimit(t *testing.T) {
	t.Parallel()

	row, tries, audit := runSwapRollbacks(t, backup.MaxSwapRollbacks+5, errSwapAttempt)

	if row.State != backup.RestoreFailed || row.Error != backup.ErrSwapRollbackLimit.Error() {
		t.Fatalf("restore = state %q, error %q; want failed with %q", row.State, row.Error,
			backup.ErrSwapRollbackLimit.Error())
	}

	if tries != backup.MaxSwapRollbacks {
		t.Fatalf("swap tries = %d, want %d", tries, backup.MaxSwapRollbacks)
	}

	if audit != (swapRollbackAudit{first: 1, limit: 1}) {
		t.Fatalf("swap rollback audit entries = %+v, want the first and the limit", audit)
	}
}

// TestRestoreSwapSucceedsBelowRollbackLimit proves that a swap that rolls
// back fewer than MaxSwapRollbacks times tries again and succeeds, with the
// audit entry of the first rollback only.
func TestRestoreSwapSucceedsBelowRollbackLimit(t *testing.T) {
	t.Parallel()

	row, tries, audit := runSwapRollbacks(t, backup.MaxSwapRollbacks-1, errSwapAttempt)

	if row.State != backup.RestoreSucceeded {
		t.Fatalf("restore = state %q, error %q; want succeeded", row.State, row.Error)
	}

	if tries != backup.MaxSwapRollbacks {
		t.Fatalf("swap tries = %d, want %d", tries, backup.MaxSwapRollbacks)
	}

	if audit != (swapRollbackAudit{first: 1, limit: 0}) {
		t.Fatalf("swap rollback audit entries = %+v, want the first only", audit)
	}
}

// TestRestoreNamesALiveFileThatStaysOpen proves that a restore whose live
// database file is not private ends failed at the first refusal, with the text
// that names the repair, and that the refusal is no swap that rolled back.
func TestRestoreNamesALiveFileThatStaysOpen(t *testing.T) {
	t.Parallel()

	for name, cause := range map[string]error{
		"wide mode": backup.ErrLiveDatabaseWide,
		"hard link": backup.ErrLiveDatabaseLinked,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			row, tries, audit := runSwapRollbacks(t, backup.MaxSwapRollbacks+20, cause)

			if row.State != backup.RestoreFailed || row.Error != cause.Error() {
				t.Fatalf("restore = state %q, error %q; want failed with %q", row.State, row.Error, cause.Error())
			}

			if tries != 1 || audit != (swapRollbackAudit{first: 0, limit: 0}) {
				t.Fatalf("swap tries = %d, rollback audit entries = %+v; want one try and no entry", tries, audit)
			}
		})
	}
}
