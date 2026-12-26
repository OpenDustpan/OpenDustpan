package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

// runningStarter starts the backup and restore rows. Every store adapter
// implements it with backup.Registry and backup.RestoreOperations.
type runningStarter interface {
	CreateBackup(ctx context.Context, r backup.Record) error
	StartRestore(ctx context.Context, r backup.RestoreRecord, start durable.StartRequest) error
}

// testSharedOneRunning starts a backup and a restore on both handles at the
// same moment, as two server instances do. The database admits one running
// backup and one running restore: the other start of each fails with the
// running error.
func testSharedOneRunning(t *testing.T, a, b Store) {
	t.Helper()

	handles := make([]runningStarter, 0, 2)

	for _, s := range []Store{a, b} {
		h, ok := s.(runningStarter)
		if !ok {
			t.Fatalf("store %T does not start backup and restore rows", s)
		}

		handles = append(handles, h)
	}

	start := time.Date(2026, time.October, 16, 12, 0, 0, 0, time.UTC)
	backupErrs := make([]error, len(handles))
	restoreErrs := make([]error, len(handles))

	var wg sync.WaitGroup

	for i, h := range handles {
		wg.Go(func() {
			backupErrs[i] = h.CreateBackup(t.Context(), backup.Record{
				StartedAt: start, EndedAt: time.Time{}, ID: backup.ID(ident.NewID("bkp-")),
				Target: "dir:/var/backups", Error: "", State: backup.StateRunning, Attempt: "",
			})
		})
		wg.Go(func() {
			id := backup.RestoreID(ident.NewID("rst-"))
			restoreErrs[i] = h.StartRestore(t.Context(), backup.RestoreRecord{
				StartedAt:        start,
				EndedAt:          time.Time{},
				ID:               id,
				BackupID:         backup.ID(ident.NewID("bkp-")),
				PreBackupID:      "",
				RequestedBy:      "admin",
				Error:            "",
				State:            backup.RestoreChecking,
				DevReport:        nil,
				CleanupWait:      "",
				CleanupDeferrals: 0,
				DataUnchecked:    false,
			}, restoreOpStart(id))
		})
	}

	wg.Wait()

	checkOneStarted(t, "backup", backupErrs, backup.ErrAlreadyRunning)
	checkOneStarted(t, "restore", restoreErrs, backup.ErrRestoreRunning)
}

// checkOneStarted proves that exactly one start of errs succeeded and every
// other one failed with running.
func checkOneStarted(t *testing.T, what string, errs []error, running error) {
	t.Helper()

	started := 0

	for _, err := range errs {
		switch {
		case err == nil:
			started++
		case errors.Is(err, running):
		default:
			t.Fatalf("start %s: %v, want nil or %v", what, err, running)
		}
	}

	if started != 1 {
		t.Fatalf("%s starts that succeeded = %d of %d, want 1: %v", what, started, len(errs), errs)
	}
}
