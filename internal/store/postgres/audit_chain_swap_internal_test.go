package postgres

import (
	"context"
	"errors"
	"net/url"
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

	base := membershipURL(t)
	s, other := openAt(t, base, ""), openAt(t, namedURL(t, base, swapWriterName), "")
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

		early = endsWithoutLockWait(ctx, t, other, ended)
	}

	if _, err = s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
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

// swapWriterName is the application name of the sessions that write the record
// during the swap.
const swapWriterName = "chain-record-writer"

// namedURL returns raw with name as the application name of its sessions.
func namedURL(t *testing.T, raw, name string) string {
	t.Helper()

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the URL of the test database does not parse")
	}

	query := u.Query()
	query.Set("application_name", name)
	u.RawQuery = query.Encode()

	return u.String()
}

// endsWithoutLockWait returns false when another session of s, the store with
// the sessions of swapWriterName, waits for a lock, and true when ended closes first. So the caller goes on only
// after the write reached the lock or finished. Each round trip is the pause
// between two asks, so the test reads no clock; the test timeout ends a wait
// that never comes.
func endsWithoutLockWait(ctx context.Context, t *testing.T, s *Store, ended <-chan struct{}) bool {
	t.Helper()

	const waiters = "SELECT count(*) FROM pg_stat_activity" +
		" WHERE datname = current_database() AND application_name = $1" +
		" AND wait_event_type = 'Lock' AND pid <> pg_backend_pid()"

	for {
		select {
		case <-ended:
			return true
		default:
		}

		var waiting int

		if err := s.pool.QueryRow(ctx, waiters, swapWriterName).Scan(&waiting); err != nil {
			t.Fatalf("ask for the lock waiters: %v", err)
		}

		if waiting > 0 {
			return false
		}
	}
}
