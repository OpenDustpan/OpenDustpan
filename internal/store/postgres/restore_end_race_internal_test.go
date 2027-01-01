package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreEndReadsTheStayUnderTheLock proves that the end of a restore
// reads its stay in maintenance mode after it has the lock of the state. An
// operator leaves the mode and enters it again in a transaction that the end
// waits for. The end must then keep the mode of the operator.
func TestRestoreEndReadsTheStayUnderTheLock(t *testing.T) {
	t.Parallel()

	s := openAt(t, membershipURL(t), "")
	id, held := storetest.StartEnteredRestore(t, s)

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction of the operator: %v", err)
	}

	t.Cleanup(func() {
		backErr := tx.Rollback(context.WithoutCancel(t.Context()))
		if backErr != nil && !errors.Is(backErr, pgx.ErrTxClosed) {
			t.Errorf("roll back the transaction of the operator: %v", backErr)
		}
	})

	q := db.New(tx)

	for _, to := range []db.SetInstallationStateIfParams{
		{Next: string(maintenance.StateNormal), Expected: string(maintenance.StateMaintenance)},
		{Next: string(maintenance.StateMaintenance), Expected: string(maintenance.StateNormal)},
	} {
		if _, err := q.SetInstallationStateIf(t.Context(), to); err != nil {
			t.Fatalf("set the state %s as an operator: %v", to.Next, err)
		}
	}

	done := make(chan error, 1)

	go func() {
		_, finishErr := s.FinishRestore(t.Context(), held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
			ID: id, State: backup.RestoreFailed, Error: "stopped", EndedAt: time.Unix(1, 0).UTC(), DevReport: nil,
			LeaveMaintenance: true, Audit: nil, LiveUnchanged: false,
		})
		done <- finishErr
	}()

	WaitUntilBlocked(t, tx, done)

	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the transaction of the operator: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("finish: %v", err)
	}

	if got, err := s.GetState(t.Context()); err != nil || got != maintenance.StateMaintenance {
		t.Fatalf("state after the end = %q, %v; want the maintenance mode of the operator", got, err)
	}
}
