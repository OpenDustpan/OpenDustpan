package notifytest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// claimOne makes the delivery dlv-1 of sub-1 to snk-1 and claims it.
func claimOne(t *testing.T, h Harness, fence namespace.Fence) notify.Delivery {
	t.Helper()

	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	held := claim(t, h, fence, now(), 1)
	if len(held) != 1 {
		t.Fatalf("Claim = %s, want one", ids(held))
	}

	return held[0]
}

// testReadClaim checks that the holder of a claim reads the sink of the
// delivery and its secret items.
func testReadClaim(t *testing.T, h Harness) {
	t.Helper()

	d := claimOne(t, h, setup(t, h))

	got, sealed, err := h.Deliveries.ReadClaim(t.Context(), scopeFor(shop), d, now())
	if err != nil {
		t.Fatalf("ReadClaim: %v", err)
	}

	want := sink("snk-1", shop)
	if got.ID != want.ID || got.Target != want.Target || got.Version != 1 {
		t.Fatalf("ReadClaim = %+v, want the sink snk-1 at version 1", got)
	}

	if refs := refsOf(sealed); !slices.Equal(refs, want.SecretRefs) || !slices.Equal(got.SecretRefs, refs) {
		t.Fatalf("secrets of ReadClaim = %v, want the refs %v of the sink", refs, want.SecretRefs)
	}

	if _, err = suiteSealer().Open(t.Context(), got, sealed); err != nil {
		t.Fatalf("Open the values of ReadClaim: %v", err)
	}
}

// testReadClaimRefuses checks that ReadClaim gives nothing without the live
// claim of a delivery of the scope.
func testReadClaimRefuses(t *testing.T, h Harness) {
	t.Helper()

	d := claimOne(t, h, setup(t, h))

	change := func(f func(d *notify.Delivery)) notify.Delivery {
		c := d
		f(&c)

		return c
	}

	cases := []struct {
		name  string
		scope notify.Scope
		d     notify.Delivery
		at    time.Time
		want  error
	}{
		{
			"another owner", scopeFor(shop),
			change(func(d *notify.Delivery) { d.Owner = "owner-x" }), now(), notify.ErrConflict,
		},
		{
			"an older version", scopeFor(shop),
			change(func(d *notify.Delivery) { d.Version-- }), now(), notify.ErrConflict,
		},
		{"a passed lease", scopeFor(shop), d, d.LeaseUntil, notify.ErrConflict},
		{"another scope", scopeFor(other), d, now(), notify.ErrNotFound},
		{
			"an unknown delivery", scopeFor(shop),
			change(func(d *notify.Delivery) { d.ID = "dlv-9" }), now(), notify.ErrNotFound,
		},
		{"no owner", scopeFor(shop), change(func(d *notify.Delivery) { d.Owner = "" }), now(), notify.ErrInvalid},
		{"no time", scopeFor(shop), d, time.Time{}, notify.ErrInvalid},
	}

	for i := range cases {
		tc := &cases[i]

		got, sealed, err := h.Deliveries.ReadClaim(t.Context(), tc.scope, tc.d, tc.at)
		if !errors.Is(err, tc.want) || got.ID != "" || sealed != nil {
			t.Errorf("ReadClaim with %s = %+v, %v; want nothing and %v", tc.name, got, err, tc.want)
		}
	}
}

// checkNoClaim checks that a read of the claim of d in shop gives nothing and
// the error want.
func checkNoClaim(
	t *testing.T, h Harness, name string, d notify.Delivery, want error,
) {
	t.Helper()

	got, sealed, err := h.Deliveries.ReadClaim(t.Context(), scopeFor(shop), d, now())
	if !errors.Is(err, want) || got.ID != "" || sealed != nil {
		t.Errorf("ReadClaim with %s = %+v, %d secrets, %v; want nothing and %v", name, got, len(sealed), err, want)
	}
}

// testReadClaimStopped checks that a claim gives nothing when its subscription
// is suspended, sends to another sink, has another creator or is gone. The
// caller cannot name another sink or subscription: the stored delivery counts.
func testReadClaimStopped(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	d := claimOne(t, h, fence)
	putSecond(t, h, fence)

	put := func(name string, f func(s *notify.Subscription), e audit.Entry) {
		s := subscriptionOf(t, h, "sub-1")
		f(&s)

		if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, e); err != nil {
			t.Fatalf("PutSubscription with %s: %v", name, err)
		}
	}

	put("a suspend", func(s *notify.Subscription) {
		s.State, s.Reason = notify.SubscriptionStateSuspended, "stopped"
	}, manage())
	checkNoClaim(t, h, "a suspended subscription", d, notify.ErrNoAccess)

	put("another sink", func(s *notify.Subscription) {
		s.State, s.Reason, s.Sink = notify.SubscriptionStateActive, "", "snk-2"
	}, manage())
	checkNoClaim(t, h, "a subscription to another sink", d, notify.ErrNoAccess)

	forged := d
	forged.Sink = "snk-2"
	checkNoClaim(t, h, "a sink that the caller changed", forged, notify.ErrNoAccess)

	put("another creator", func(s *notify.Subscription) {
		s.Sink, s.CreatedBy = "snk-1", creatorID("bob")
	}, manageBy("bob"))
	checkNoClaim(t, h, "another creator", d, notify.ErrNoAccess)

	if err := h.Subscriptions.DeleteSubscription(t.Context(), "sub-1", fence, manage()); err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}

	// The delete takes the pending deliveries of the subscription with it.
	checkNoClaim(t, h, "a deleted subscription", d, notify.ErrNotFound)
}

// testReadClaimNoSink checks that a claim whose sink is gone gives ErrPermanent,
// also when another scope has a sink with that ID.
func testReadClaimNoSink(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)

	enqueue(t, h, fence, contactDelivery("dlv-1", "snk-late"))

	held := claim(t, h, fence, now(), 1)
	if len(held) != 1 {
		t.Fatalf("Claim = %s, want one", ids(held))
	}

	checkNoClaim(t, h, "no sink", held[0], notify.ErrPermanent)

	// Another scope can make a sink with the ID later.
	otherFence, err := h.Domain.CreateNamespace(t.Context(), other)
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	// An email sink has no secret items, so only the check of the scope of the
	// sink row stops it.
	late := withRefs(sink("snk-late", other))
	late.Kind, late.Target = notify.SinkEmail, "ops@example.com"

	if err := h.Subscriptions.PutSink(t.Context(), late, nil, otherFence, entry(other)); err != nil {
		t.Fatalf("PutSink of another scope: %v", err)
	}

	checkNoClaim(t, h, "a sink of another scope", held[0], notify.ErrPermanent)

	// A change of that sink skips no delivery of this scope: the claim is live.
	late.Version, late.Target = 1, "alerts@example.com"

	if err := h.Subscriptions.PutSink(t.Context(), late, nil, otherFence, entry(other)); err != nil {
		t.Fatalf("PutSink with a new address: %v", err)
	}

	checkNoClaim(t, h, "a changed sink of another scope", held[0], notify.ErrPermanent)
}

// testReadClaimAfterRecord checks that a recorded delivery has no claim to read.
func testReadClaimAfterRecord(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	d := claimOne(t, h, fence)

	if err := h.Deliveries.Record(t.Context(), fence, attempt(d, now())); err != nil {
		t.Fatalf("Record: %v", err)
	}

	checkNoClaim(t, h, "a recorded delivery", d, notify.ErrConflict)
}

// testReadClaimAfterSinkChange checks that a claim from before a change of the
// place of the sink reads nothing, also after the creator approved the new
// place, so a delivery that was routed to the old place never gets the new one.
func testReadClaimAfterSinkChange(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	d := claimOne(t, h, fence)

	next := withRefs(sink("snk-1", shop), "itm-new-url", "itm-snk-1")
	next.Version = 1

	sealed := []notify.SealedSecret{secret(t.Context(), next, "itm-new-url")}
	if err := h.Subscriptions.PutSink(t.Context(), next, sealed, fence, manage()); err != nil {
		t.Fatalf("PutSink with a new URL: %v", err)
	}

	checkNoClaim(t, h, "a new URL", d, notify.ErrConflict)

	again := subscriptionOf(t, h, "sub-1")
	again.State, again.Reason = notify.SubscriptionStateActive, ""

	if err := h.Subscriptions.PutSubscription(t.Context(), again, fence, manage()); err != nil {
		t.Fatalf("PutSubscription active: %v", err)
	}

	checkNoClaim(t, h, "a new URL that the creator approved", d, notify.ErrConflict)
}

// testSinkChangeSkipsMoved checks that a change of the place of a sink skips a
// pending delivery to it whose subscription sends to another sink at that time,
// and a delivery with no subscription. So the subscription can come back and the
// old delivery does not go to the new place.
func testSinkChangeSkipsMoved(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	d := claimOne(t, h, fence)
	putSecond(t, h, fence)
	enqueue(t, h, fence, contactDelivery("dlv-2", "snk-1"), contactDelivery("dlv-3", "snk-2"))

	move := func(to string) {
		s := subscriptionOf(t, h, "sub-1")
		s.Sink = to

		if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manage()); err != nil {
			t.Fatalf("PutSubscription to %s: %v", to, err)
		}
	}

	move("snk-2")
	changeTarget(t, h, fence, "alice")
	move("snk-1")

	checkNoClaim(t, h, "a subscription that moved away and back", d, notify.ErrConflict)

	if got := claim(t, h, fence, now().Add(time.Hour), 10); ids(got) != "[dlv-3]" {
		t.Fatalf("Claim after the sink change = %s, want only dlv-3 of the other sink", ids(got))
	}
}

// contactDelivery returns the delivery id to a contact at the sink, with no
// subscription.
func contactDelivery(id, sink string) notify.Delivery {
	d := delivery(id, "ntf-1", now())
	d.Subscription, d.Contact, d.Sink = "", id+"@example.com", sink

	return d
}

// testReadClaimStoredSink checks that the stored delivery names the sink of a
// read, and not the delivery of the caller.
func testReadClaimStoredSink(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	putSink(t, h, fence)
	putSecond(t, h, fence)
	enqueue(t, h, fence, contactDelivery("dlv-1", "snk-1"))

	held := claim(t, h, fence, now(), 1)
	if len(held) != 1 {
		t.Fatalf("Claim = %s, want one", ids(held))
	}

	held[0].Sink = "snk-2"

	got, _, err := h.Deliveries.ReadClaim(t.Context(), scopeFor(shop), held[0], now())
	if err != nil || got.ID != "snk-1" {
		t.Fatalf("ReadClaim = %s, %v; want the stored sink snk-1", got.ID, err)
	}
}

// testReadClaimDuringRotation checks that each read during rotations of a
// signing key gives a sink and the secret items of the same version.
func testReadClaimDuringRotation(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	d := claimOne(t, h, fence)
	done := make(chan error, 1)

	var wg sync.WaitGroup

	wg.Go(func() { done <- rotateKeys(t.Context(), h, fence) })
	defer wg.Wait()

	for {
		checkOneVersion(t, h, d)

		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}

			return
		default:
		}
	}
}

// keyRef returns the ref of the signing key of snk-1 at the sink version.
func keyRef(version int64) string {
	if version == 1 {
		return "itm-snk-1"
	}

	return fmt.Sprintf("itm-snk-1-key-%d", version)
}

// rotateKeys replaces the signing key of snk-1 a number of times.
func rotateKeys(ctx context.Context, h Harness, fence namespace.Fence) error {
	const rotations = 20

	s := sink("snk-1", shop)
	url := s.SecretRefs[0]

	for version := range int64(rotations) {
		if version == 0 {
			continue
		}

		ref := keyRef(version + 1)
		s.Version, s.SecretRefs = version, []string{url, ref}

		sealed := []notify.SealedSecret{secret(ctx, s, ref)}
		if err := h.Subscriptions.PutSink(ctx, s, sealed, fence, manage()); err != nil {
			return fmt.Errorf("PutSink over version %d: %w", version, err)
		}
	}

	return nil
}

// checkOneVersion checks that a read of the claim of d gives snk-1 with the
// signing key of its version.
func checkOneVersion(t *testing.T, h Harness, d notify.Delivery) {
	t.Helper()

	got, sealed, err := h.Deliveries.ReadClaim(t.Context(), scopeFor(shop), d, now())
	if err != nil {
		t.Fatalf("ReadClaim during a rotation: %v", err)
	}

	refs := refsOf(sealed)
	if want := keyRef(got.Version); len(refs) != 2 || refs[1] != want {
		t.Fatalf("ReadClaim at sink version %d has the refs %v, want the key %s", got.Version, refs, want)
	}
}
