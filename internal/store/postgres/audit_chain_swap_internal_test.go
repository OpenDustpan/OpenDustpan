package postgres

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreSwapLosesNoChainRecordWrite proves that a write of the audit
// chain record during the swap of a restore is not lost. The swap is held
// after it copied the record, and another instance then marks a wait. The
// write must be in the record after the swap, or must fail with
// audit.ErrChainRecordChanged so that its caller decides again.
func TestRestoreSwapLosesNoChainRecordWrite(t *testing.T) {
	t.Parallel()

	url := membershipURL(t)
	s, other := openAt(t, url, ""), openAt(t, url, "")
	staged := storetest.StageRestoreArea(t, s)

	old, err := other.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("read the chain record: %v", err)
	}

	next := old
	next.Pending = !old.Pending

	var (
		writeErr error
		early    bool
	)

	ended := make(chan struct{})

	s.swapBeforeLockHook = func(ctx context.Context) {
		go func() {
			defer close(ended)

			writeErr = other.SwapChainRecord(ctx, old, next)
		}()

		early = endsWithoutLockWait(t, other, ended)
	}

	if _, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("swap: %v", err)
	}

	<-ended

	got, err := s.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("read the chain record after the swap: %v", err)
	}

	if writeErr == nil && got.Pending != next.Pending {
		t.Errorf("the write succeeded, and the record after the swap = %+v has lost it", got)
	}

	if writeErr != nil && !errors.Is(writeErr, audit.ErrChainRecordChanged) {
		t.Errorf("write during the swap = %v, want nil or ErrChainRecordChanged", writeErr)
	}

	if early {
		t.Error("the write did not wait for the swap")
	}
}

// endsWithoutLockWait returns false when a session of the database of s waits
// for a lock, and true when ended closes first. So the caller goes on only
// after the write reached the lock or finished. Each round trip is the pause
// between two asks, so the test reads no clock; the test timeout ends a wait
// that never comes.
func endsWithoutLockWait(t *testing.T, s *Store, ended <-chan struct{}) bool {
	t.Helper()

	const waiters = "SELECT count(*) FROM pg_stat_activity" +
		" WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid()"

	for {
		select {
		case <-ended:
			return true
		default:
		}

		var waiting int

		if err := s.pool.QueryRow(t.Context(), waiters).Scan(&waiting); err != nil {
			t.Fatalf("ask for the lock waiters: %v", err)
		}

		if waiting > 0 {
			return false
		}
	}
}
