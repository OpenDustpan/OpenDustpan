package dustpan

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// outageBeats is a durable store that counts the heartbeats, and that cannot
// reach its database while down is true.
type outageBeats struct {
	DurableStore

	calls int
	down  bool
}

func (o *outageBeats) Beat(context.Context, string, time.Duration) error {
	o.calls++

	if o.down {
		return fmt.Errorf("beat: %w", namespace.ErrUnreachable)
	}

	return nil
}

// claimFor calls the heartbeat as a busy claim loop does, 10 times in each
// second, for d.
func claimFor(t *testing.T, w *workerWatch, d time.Duration) {
	t.Helper()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for end := time.Now().Add(d); time.Now().Before(end); <-ticker.C {
		w.beatIfDue(t.Context())
	}
}

// TestHeartbeatBacksOffDuringOutage bounds the heartbeat writes in an outage of
// 60 seconds, and proves that the worker beats soon after the outage and then
// at its normal rate.
func TestHeartbeatBacksOffDuringOutage(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := &outageBeats{DurableStore: nil, calls: 0, down: true}
		w := newTestWatch(store, workerOnly(), 0, time.Now)

		claimFor(t, w, time.Minute)

		if store.calls < 2 || store.calls > 20 {
			t.Fatalf("heartbeats in an outage of 60 seconds = %d, want 2 to 20", store.calls)
		}

		store.down, store.calls = false, 0
		period := w.leasePeriod() / heartbeatDivisor

		claimFor(t, w, period+time.Second)

		if store.calls == 0 {
			t.Fatalf("no heartbeat within %v after the outage", period)
		}

		store.calls = 0

		claimFor(t, w, 4*period)

		if store.calls < 3 || store.calls > 5 {
			t.Fatalf("heartbeats in 4 periods after the outage = %d, want 3 to 5", store.calls)
		}
	})
}
