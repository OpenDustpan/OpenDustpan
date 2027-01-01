package audit_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestLagSecondsUpToDate(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)

	if got := audit.LagSeconds(time.Time{}, now); got != 0 {
		t.Fatalf("lag with no pending entry = %v, want 0", got)
	}

	future := now.Add(time.Minute)
	if got := audit.LagSeconds(future, now); got != 0 {
		t.Fatalf("lag with a future entry = %v, want 0", got)
	}
}

func TestLagSecondsBehind(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)
	oldest := now.Add(-90 * time.Second)

	if got := audit.LagSeconds(oldest, now); got != 90 {
		t.Fatalf("lag = %v, want 90", got)
	}
}

// lagHook collects the entries lags of the lag hook across goroutines.
type lagHook struct {
	mu  sync.Mutex
	got []int64
}

func (h *lagHook) hook(_ string, entries int64) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.got = append(h.got, entries)
}

func (h *lagHook) last() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()

	if len(h.got) == 0 {
		return -1
	}

	return h.got[len(h.got)-1]
}

// TestLagEntriesGrowsWhileTheReceiverIsDown proves that the delivery lag in
// entries grows while the receiver is down and returns to 0 after it
// recovers: two entries wait while the sink is down, one more arrives, and
// the shipper delivers all three once the sink is up.
func TestLagEntriesGrowsWhileTheReceiverIsDown(t *testing.T) {
	t.Parallel()

	feed := newMemFeed(map[namespace.Name]int{"acme": 2})
	sink := &memSink{refuse: "", batches: nil, mu: sync.Mutex{}, down: true}
	lags := &lagHook{mu: sync.Mutex{}, got: nil}

	s, err := audit.NewShipper(audit.ShipperConfig{
		Feed:          feed,
		Namespaces:    feed,
		Logger:        nil,
		OnShipped:     nil,
		OnFailure:     nil,
		OnSkipped:     nil,
		OnLag:         nil,
		OnLagEntries:  lags.hook,
		Now:           nil,
		Sinks:         []audit.ShipSink{shipSink("siem", sink)},
		InstanceID:    "",
		Leases:        nil,
		LeaseTTL:      0,
		RenewInterval: 0,
	})
	if err != nil {
		t.Fatalf("new shipper: %v", err)
	}

	if err := s.ShipOnce(t.Context()); err == nil {
		t.Fatal("ship once to a down sink: got nil, want an error")
	}

	if got, err := s.LagEntries(t.Context(), "siem"); err != nil || got != 2 {
		t.Fatalf("lag while down = %d, %v, want 2, nil", got, err)
	}

	appendAcmeEntries(feed, 3)

	if got, err := s.LagEntries(t.Context(), "siem"); err != nil || got != 3 {
		t.Fatalf("lag after one more entry = %d, %v, want 3, nil", got, err)
	}

	sink.setDown(false)

	if err := s.ShipOnce(t.Context()); err != nil {
		t.Fatalf("ship once after recovery: %v", err)
	}

	if got, err := s.LagEntries(t.Context(), "siem"); err != nil || got != 0 {
		t.Fatalf("lag after recovery = %d, %v, want 0, nil", got, err)
	}

	if got := sink.sequences(); fmt.Sprint(got) != "[acme/1 acme/2 acme/3]" {
		t.Fatalf("shipped %v, want [acme/1 acme/2 acme/3]", got)
	}

	if got := lags.last(); got != 0 {
		t.Fatalf("last lag of the hook = %d, want 0", got)
	}
}

// newLagShipper builds a shipper of the sink "siem" for holder that reports its
// lag in entries to the returned hook.
func newLagShipper(
	t *testing.T, feed *memFeed, leases audit.SinkLeaser, holder string, sink *memSink,
) (*audit.Shipper, *lagHook) {
	t.Helper()

	lags := &lagHook{mu: sync.Mutex{}, got: []int64{0}}

	s, err := audit.NewShipper(audit.ShipperConfig{
		Feed:          feed,
		Namespaces:    feed,
		Logger:        nil,
		OnShipped:     nil,
		OnFailure:     nil,
		OnSkipped:     nil,
		OnLag:         nil,
		OnLagEntries:  lags.hook,
		Now:           nil,
		Sinks:         []audit.ShipSink{shipSink("siem", sink)},
		InstanceID:    holder,
		Leases:        leases,
		LeaseTTL:      0,
		RenewInterval: 0,
	})
	if err != nil {
		t.Fatalf("new shipper: %v", err)
	}

	return s, lags
}

// upSink returns a sink that takes each entry.
func upSink() *memSink {
	return &memSink{refuse: "", batches: nil, mu: sync.Mutex{}, down: false}
}

// TestLagWithoutTheLease proves that a shipper that lost the lease of a sink
// reports the lag of the shared cursor, and not the lag of its own last round.
func TestLagWithoutTheLease(t *testing.T) {
	t.Parallel()

	feed, leases := newMemFeed(map[namespace.Name]int{"acme": 2}), newMemLeaser()
	down := &memSink{refuse: "", batches: nil, mu: sync.Mutex{}, down: true}
	first, lost := newLagShipper(t, feed, leases, "ins-a", down)
	second, holds := newLagShipper(t, feed, leases, "ins-b", upSink())

	if err := first.ShipOnce(t.Context()); err == nil || lost.last() != 2 {
		t.Fatalf("round to a down sink = %v with the lag %d, want an error and 2", err, lost.last())
	}

	leases.drop("siem")

	if err := second.ShipOnce(t.Context()); err != nil || holds.last() != 0 {
		t.Fatalf("round of the new holder = %v with the lag %d, want no error and 0", err, holds.last())
	}

	if err := first.ShipOnce(t.Context()); err != nil || lost.last() != 0 {
		t.Fatalf("round without the lease = %v with the lag %d, want no error and 0", err, lost.last())
	}
}

// refusingLeaser is a lease store that fails each take.
type refusingLeaser struct{ audit.SinkLeaser }

func (refusingLeaser) AcquireSinkLease(context.Context, string, string, time.Duration) (durable.Claim, error) {
	return durable.Claim{}, errLeaseStore
}

var errLeaseStore = errors.New("lease store failed")

// TestRunReportsTheLagWithoutTheLease proves the same for the loop of Run, for a
// shipper that does not get the lease and for one whose lease take fails.
func TestRunReportsTheLagWithoutTheLease(t *testing.T) {
	t.Parallel()

	for name, leaser := range map[string]func(*memLeaser) audit.SinkLeaser{
		"another holder":    func(l *memLeaser) audit.SinkLeaser { return l },
		"failed lease take": func(l *memLeaser) audit.SinkLeaser { return refusingLeaser{SinkLeaser: l} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				feed, leases := newMemFeed(map[namespace.Name]int{"acme": 3}), newMemLeaser()
				if _, err := leases.AcquireSinkLease(t.Context(), "siem", "ins-other", time.Hour); err != nil {
					t.Fatalf("take the lease: %v", err)
				}

				sink := upSink()
				s, lags := newLagShipper(t, feed, leaser(leases), "ins-a", sink)

				ctx, cancel := context.WithTimeout(t.Context(), audit.DefaultShipInterval+time.Second)
				defer cancel()

				s.Run(ctx)

				if got := lags.last(); got != 3 || len(sink.sequences()) != 0 {
					t.Errorf("lag = %d with %v shipped, want 3 with nothing shipped", got, sink.sequences())
				}
			})
		})
	}
}
