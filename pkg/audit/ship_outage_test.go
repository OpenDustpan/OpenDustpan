package audit_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// outageLeaser cannot reach its database, and records the time of each call.
type outageLeaser struct {
	audit.SinkLeaser

	now   func() time.Time
	mu    sync.Mutex
	calls []time.Time
}

func (l *outageLeaser) AcquireSinkLease(context.Context, string, string, time.Duration) (durable.Claim, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.calls = append(l.calls, l.now())

	return durable.Claim{}, fmt.Errorf("take the lease: %w", namespace.ErrUnreachable)
}

// TestShippingBacksOffDuringOutage bounds the store calls of the shipping of
// one sink in an outage of 60 seconds, and proves that each wait has a random
// part below the doubled wait.
func TestShippingBacksOffDuringOutage(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		leases := &outageLeaser{SinkLeaser: nil, now: time.Now, mu: sync.Mutex{}, calls: nil}
		s := newLeasedShipperFull(t, leasedShipperConfig{
			feed: newMemFeed(map[namespace.Name]int{"acme": 1}), leases: leases, holder: "ins-a",
			sink: &timeoutSink{mu: sync.Mutex{}, calls: 0},
			ttl:  time.Minute, renew: 20 * time.Second, interval: time.Second,
			logger: slog.New(slog.DiscardHandler), onFailure: nil,
		})

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		s.Run(ctx)

		if n := len(leases.calls); n < 4 || n > 9 {
			t.Fatalf("store calls in an outage of 60 seconds = %d, want 4 to 9", n)
		}

		short := 0

		for i, limit := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second} {
			wait := leases.calls[i+1].Sub(leases.calls[i])
			if wait > limit || wait < limit*3/4 {
				t.Errorf("wait after failure %d = %v, want %v to %v", i+1, wait, limit*3/4, limit)
			}

			if wait < limit {
				short++
			}
		}

		if short == 0 {
			t.Error("no wait has a random part")
		}
	})
}
