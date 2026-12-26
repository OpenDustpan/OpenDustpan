package notifytest

import (
	"errors"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
)

// testEnqueueAfterChange checks that a delivery that was routed before a change
// of its subscription or of the place of its sink is not stored after it.
func testEnqueueAfterChange(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	routed := routedFor(t, h, scopeFor(shop))
	d := delivery("dlv-1", "ntf-1", now())

	refused := func(name string, read []notify.Subscription) {
		t.Helper()

		// The second delivery names no subscription. It is refused with the first.
		all := []notify.Delivery{contactDelivery("dlv-2", "snk-1"), d}
		if err := h.Deliveries.Enqueue(t.Context(), fence, all, read); !errors.Is(err, notify.ErrConflict) {
			t.Fatalf("Enqueue after %s: err = %v, want ErrConflict", name, err)
		}

		if scopes, err := h.Deliveries.DueScopes(t.Context(), now()); err != nil || len(scopes) != 0 {
			t.Fatalf("DueScopes after %s = %v (%v), want none: a refused call stores nothing", name, scopes, err)
		}
	}

	refused("a route that did not read the subscription", nil)

	changeTarget(t, h, fence)
	refused("a new URL", routed)

	again := subscriptionOf(t, h, "sub-1")
	again.State, again.Reason = notify.SubscriptionStateActive, ""

	if err := h.Subscriptions.PutSubscription(t.Context(), again, fence, manage()); err != nil {
		t.Fatalf("PutSubscription active: %v", err)
	}

	refused("a new URL that the creator approved", routed)

	// A route that read the approved subscription stores its delivery.
	enqueue(t, h, fence, d)

	if got := claim(t, h, fence, now(), 10); ids(got) != "[dlv-1]" {
		t.Fatalf("Claim = %s, want [dlv-1]", ids(got))
	}
}

// testEnqueueAfterRotation checks that a change of only the signing keys between
// the route and Enqueue refuses nothing: the place is the same.
func testEnqueueAfterRotation(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	routed := routedFor(t, h, scopeFor(shop))

	if err := rotateKeys(t.Context(), h, fence); err != nil {
		t.Fatal(err)
	}

	err := h.Deliveries.Enqueue(t.Context(), fence, []notify.Delivery{delivery("dlv-1", "ntf-1", now())}, routed)
	if err != nil {
		t.Fatalf("Enqueue after a rotation: %v", err)
	}
}

// testEnqueueDeletedSubscription checks that the delivery of a subscription that
// was deleted after the route is stored: the reference to it is history.
func testEnqueueDeletedSubscription(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	routed := routedFor(t, h, scopeFor(shop))

	if err := h.Subscriptions.DeleteSubscription(t.Context(), "sub-1", fence, manage()); err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}

	err := h.Deliveries.Enqueue(t.Context(), fence, []notify.Delivery{delivery("dlv-1", "ntf-1", now())}, routed)
	if err != nil {
		t.Fatalf("Enqueue after the delete: %v", err)
	}
}

// testEnqueueDuringSinkChange runs Enqueue and a change of the URL at the same
// time. In each order, no delivery of the old route is pending at the end, and
// neither call fails for another reason than the change.
func testEnqueueDuringSinkChange(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	routed := routedFor(t, h, scopeFor(shop))
	start := make(chan struct{})

	var (
		wg     sync.WaitGroup
		enqErr error
	)

	wg.Go(func() {
		<-start

		enqErr = h.Deliveries.Enqueue(
			t.Context(), fence, []notify.Delivery{delivery("dlv-1", "ntf-1", now())}, routed,
		)
	})

	close(start)
	changeTarget(t, h, fence)
	wg.Wait()

	if enqErr != nil && !errors.Is(enqErr, notify.ErrConflict) {
		t.Fatalf("Enqueue during a new URL: err = %v, want nil or ErrConflict", enqErr)
	}

	if got := claim(t, h, fence, now(), 10); len(got) != 0 {
		t.Fatalf("Claim after the new URL = %s, want none", ids(got))
	}
}
