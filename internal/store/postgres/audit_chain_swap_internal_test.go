package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// chainWriteWait is how long the swap stays open for a write of the chain
// record that does not wait for it. A write that waits ends after the swap.
const chainWriteWait = 2 * time.Second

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

	written := make(chan error, 1)
	early := false

	s.swapBeforeLockHook = func(ctx context.Context) {
		go func() { written <- other.SwapChainRecord(ctx, old, next) }()

		select {
		case writeErr := <-written:
			early = true
			written <- writeErr
		case <-time.After(chainWriteWait):
		}
	}

	if _, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("swap: %v", err)
	}

	writeErr := <-written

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
