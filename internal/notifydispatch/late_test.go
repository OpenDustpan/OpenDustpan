package notifydispatch_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// lateStore changes the database one time, just before a dispatcher stores the
// deliveries that it routed.
type lateStore struct {
	notifStore

	once   sync.Once
	change func()
}

func (s *lateStore) Enqueue(
	ctx context.Context, fence namespace.Fence, ds []notify.Delivery, routed []notify.Subscription,
) error {
	s.once.Do(s.change)

	if err := s.notifStore.Enqueue(ctx, fence, ds, routed); err != nil {
		return fmt.Errorf("the store of the double: %w", err)
	}

	return nil
}

// TestANewURLDuringARouteRoutesAgain proves that a delivery that was routed to
// the old URL is not stored after the URL changed, also when the creator
// approves the new URL at once. The cursor stays, so the next round routes the
// notification again from the approved subscription.
//
// Removal test: store the deliveries with no check of the subscriptions, and
// the first round leaves a delivery.
func TestANewURLDuringARouteRoutesAgain(t *testing.T) {
	t.Parallel()

	onEachStore(t, func(r *rig) {
		r.seed()

		before := r.cursor()
		inner := r.st
		r.st = &lateStore{notifStore: inner, once: sync.Once{}, change: func() {
			r.newURL()
			r.setState(notify.SubscriptionStateActive, "")
		}}
		r.runOnce()
		r.st = inner

		if hist := r.history("sub-1"); len(hist) != 0 {
			r.t.Fatalf("History after the change = %+v, want none", hist)
		}

		if after := r.cursor(); after != before {
			r.t.Fatalf("cursor = %d, want %d: the round routed nothing", after, before)
		}

		r.runOnce()

		if hist := r.history("sub-1"); !slices.ContainsFunc(hist, isNtf1) {
			r.t.Fatalf("History after the next round = %+v, want a delivery of ntf-1", hist)
		}
	})
}
