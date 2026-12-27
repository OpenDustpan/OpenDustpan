package notifytest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// changeTarget gives the sink snk-1 at version 1 a new target, with the
// audit entry of subject.
func changeTarget(t *testing.T, h Harness, fence namespace.Fence, subject string) {
	t.Helper()

	changed := sink("snk-1", shop)
	changed.Version, changed.Target = 1, "hooks.example.net"

	if err := h.Subscriptions.PutSink(t.Context(), changed, nil, fence, manageBy(subject)); err != nil {
		t.Fatalf("PutSink with a new target: %v", err)
	}
}

// deliverOne claims the due delivery with the oldest time at the time at,
// and records it as delivered.
func deliverOne(t *testing.T, h Harness, fence namespace.Fence, at time.Time) {
	t.Helper()

	got := claim(t, h, fence, at, 1)
	if len(got) != 1 {
		t.Fatalf("Claim = %s, want one", ids(got))
	}

	if err := h.Deliveries.Record(t.Context(), fence, attempt(got[0], at)); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

// states returns the state of each delivery of ds, by ID.
func states(ds []notify.Delivery) string {
	slices.SortFunc(ds, func(a, b notify.Delivery) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})

	out := make([]string, 0, len(ds))
	for i := range ds {
		out = append(out, ds[i].ID+"="+string(ds[i].State))
	}

	return fmt.Sprint(out)
}

// putSecond creates the sink snk-2 in shop.
func putSecond(t *testing.T, h Harness, fence namespace.Fence) {
	t.Helper()

	s := sink("snk-2", shop)
	if err := h.Subscriptions.PutSink(t.Context(), s, fresh(t.Context(), s), fence, manage()); err != nil {
		t.Fatalf("PutSink snk-2: %v", err)
	}
}

// testSinkChangeSkipsPending checks that a change of the target of a sink
// skips each pending delivery of its subscriptions, a claimed one
// included, and leaves the stopped deliveries and the deliveries of
// another sink as they are.
func testSinkChangeSkipsPending(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	putSecond(t, h, fence)

	two := subscription("snk-2")
	two.ID = "sub-2"

	if err := h.Subscriptions.PutSubscription(t.Context(), two, fence, manage()); err != nil {
		t.Fatalf("PutSubscription sub-2: %v", err)
	}

	ofTwo := delivery("dlv-4", "ntf-1", now().Add(3*time.Minute))
	ofTwo.Subscription, ofTwo.Sink = "sub-2", "snk-2"

	enqueue(t, h, fence,
		delivery("dlv-1", "ntf-3", now().Add(2*time.Minute)),
		delivery("dlv-2", "ntf-2", now().Add(time.Minute)),
		delivery("dlv-3", "ntf-1", now()),
		ofTwo,
	)

	deliverOne(t, h, fence, now())

	held, err := h.Deliveries.Claim(t.Context(), fence, claimAt(now().Add(time.Minute), 1))
	if err != nil || len(held) != 1 {
		t.Fatalf("Claim = %s (%v), want one", ids(held), err)
	}

	changeTarget(t, h, fence, "alice")

	if got := states(history(t, h, shop)); got != "[dlv-1=skipped dlv-2=skipped dlv-3=delivered]" {
		t.Fatalf("deliveries of sub-1 after the sink change = %s, want the pending ones skipped", got)
	}

	ds := history(t, h, shop)
	for i := range ds {
		if ds[i].State == notify.DeliverySkipped && !ds[i].DeliveredAt.Equal(now()) {
			t.Fatalf("skipped %s stopped at %s, want %s", ds[i].ID, ds[i].DeliveredAt, now())
		}
	}

	err = h.Deliveries.Record(t.Context(), fence, attempt(held[0], now().Add(time.Minute)))
	if !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("Record of a claim from before the sink change: err = %v, want ErrConflict", err)
	}

	if got := claim(t, h, fence, now().Add(time.Hour), 10); ids(got) != "[dlv-4]" {
		t.Fatalf("Claim after the sink change = %s, want only dlv-4 of the other sink", ids(got))
	}
}

// testRedeliverAfterSinkChange checks that Redeliver refuses a delivery
// while its subscription is suspended, has another creator, or sends to
// another sink, and accepts it again when the creator of the delivery
// approves the subscription for the sink of the delivery.
func testRedeliverAfterSinkChange(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))
	deliverOne(t, h, fence, now())
	changeTarget(t, h, fence, "alice")

	redeliver := func(when string, want error) {
		t.Helper()

		err := h.Deliveries.Redeliver(
			t.Context(), "dlv-1", now().Add(notify.RetryWait(1)), fence, manage(),
		)
		if !errors.Is(err, want) || (want == nil && err != nil) {
			t.Fatalf("Redeliver %s: err = %v, want %v", when, err, want)
		}
	}

	redeliver("while the subscription is suspended", notify.ErrConflict)

	put := func(subject, sinkID string) {
		t.Helper()

		s := subscriptionOf(t, h, "sub-1")
		s.State, s.Reason, s.Sink, s.CreatedBy = notify.SubscriptionStateActive, "", sinkID, creatorID(subject)

		if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manageBy(subject)); err != nil {
			t.Fatalf("PutSubscription of %s: %v", subject, err)
		}
	}

	put("bob", "snk-1")
	redeliver("after a resume of another person", notify.ErrConflict)

	putSecond(t, h, fence)

	put("alice", "snk-2")
	redeliver("when the subscription sends to another sink", notify.ErrConflict)

	if got := states(history(t, h, shop)); got != "[dlv-1=delivered]" {
		t.Fatalf("dlv-1 after the refused redeliveries = %s, want delivered", got)
	}

	put("alice", "snk-1")
	redeliver("when the creator of the delivery approved the sink", nil)
}

// testSinkChangeNotices checks that a change of the target of a sink
// appends one notice subscription.suspended for each active subscription
// of the sink, to the administrators and to its earlier creator, and that
// a new name appends none.
func testSinkChangeNotices(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	three := subscription("snk-1")
	three.ID = "sub-3"

	paused := subscription("snk-1")
	paused.ID, paused.State, paused.Reason = "sub-4", notify.SubscriptionStateSuspended, "paused"

	puts := []struct {
		s       notify.Subscription
		subject string
	}{{three, "carol"}, {paused, "alice"}}

	for i := range puts {
		puts[i].s.CreatedBy = creatorID(puts[i].subject)

		err := h.Subscriptions.PutSubscription(t.Context(), puts[i].s, fence, manageBy(puts[i].subject))
		if err != nil {
			t.Fatalf("PutSubscription %s: %v", puts[i].s.ID, err)
		}
	}

	renamed := sink("snk-1", shop)
	renamed.Version, renamed.Name = 1, "Ops team"

	if err := h.Subscriptions.PutSink(t.Context(), renamed, nil, fence, manage()); err != nil {
		t.Fatalf("PutSink with a new name: %v", err)
	}

	if got, err := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10); err != nil || len(got) != 0 {
		t.Fatalf("notifications after a new name = %d (%v), want none", len(got), err)
	}

	changed := renamed
	changed.Version, changed.Target = 2, "hooks.example.net"

	if err := h.Subscriptions.PutSink(t.Context(), changed, nil, fence, manageBy("dave")); err != nil {
		t.Fatalf("PutSink with a new target: %v", err)
	}

	got, err := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("notifications after a new target = %d (%v), want one for sub-1 and one for sub-3", len(got), err)
	}

	creators := map[string]string{"sub-1": creatorID("alice"), "sub-3": creatorID("carol")}

	for i := range got {
		checkNotice(t, got[i], creators)
	}

	if got[0].ObjectID == got[1].ObjectID {
		t.Fatalf("notices = %s and %s, want one for each subscription", got[0].ObjectID, got[1].ObjectID)
	}
}

// checkNotice checks that n is the notice of the sink change of dave to
// the sink version 3 for a subscription of creators, to the
// administrators and to its creator.
func checkNotice(t *testing.T, n notify.Notification, creators map[string]string) {
	t.Helper()

	creator, ok := creators[n.ObjectID]
	if !ok || n.Type != notify.SubscriptionSuspended || !n.Scope.SameID(scopeOfShop()) || n.Subject != "dave" ||
		n.Attributes["sink"] != "snk-1" || n.Attributes["subscription"] != n.ObjectID {
		t.Fatalf("notice = %+v, want subscription.suspended of sub-1 or sub-3 by dave", n)
	}

	if n.Object != notify.NotificationsObject(scopeOfShop()) || n.DedupeKey != n.ObjectID+"/sink-changed/3" {
		t.Fatalf("notice of %s has object %s and dedupe key %s, want the notifications of shop and %s/sink-changed/3",
			n.ObjectID, n.Object, n.DedupeKey, n.ObjectID)
	}

	want := []notify.Recipient{
		{Principal: "", Group: "", Admins: true},
		{Principal: creator, Group: "", Admins: false},
	}
	if !slices.Equal(n.Recipients, want) {
		t.Fatalf("recipients of the notice of %s = %+v, want the administrators and %s", n.ObjectID,
			n.Recipients, creator)
	}
}

// testSinkSecretRefs checks that a ref of a sink names one value for
// good: the store refuses a new value under a ref that the scope holds or
// held, and a ref with no value of the sink.
func testSinkSecretRefs(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	putSink(t, h, fence)
	checkSecrets(t, h, "[key of itm-snk-1-url key of itm-snk-1]")

	s := sink("snk-1", shop)
	s.Version = 1

	refused := []struct {
		name    string
		s       notify.Sink
		secrets []notify.SealedSecret
	}{
		{"a new value under the stored ref", s, []notify.SealedSecret{sealed(t.Context(), s, "itm-snk-1", "new")}},
		{
			"a new value for a ref that the sink does not name",
			s,
			[]notify.SealedSecret{secret(t.Context(), s, "itm-x")},
		},
		{"the URL item in the place of the signing key", withRefs(s, "itm-snk-1-url", "itm-snk-1-url"), nil},
		{"a new sink with no value", sink("snk-2", shop), nil},
		{
			"a new sink that names the ref of another sink",
			withRefs(sink("snk-2", shop), "itm-snk-1-url", "itm-snk-1"),
			nil,
		},
	}

	for i := range refused {
		tc := &refused[i]

		err := h.Subscriptions.PutSink(t.Context(), tc.s, tc.secrets, fence, manage())
		if !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("PutSink with %s: err = %v, want ErrInvalid", tc.name, err)
		}
	}

	checkSecrets(t, h, "[key of itm-snk-1-url key of itm-snk-1]")

	// A new URL item keeps the signing key: only the first ref is new.
	newURL := withRefs(s, "itm-snk-1-url2", "itm-snk-1")
	err := h.Subscriptions.PutSink(
		t.Context(),
		newURL,
		[]notify.SealedSecret{secret(t.Context(), s, "itm-snk-1-url2")},
		fence,
		manage(),
	)
	if err != nil {
		t.Fatalf("PutSink with a new URL item: %v", err)
	}

	checkSecrets(t, h, "[key of itm-snk-1-url2 key of itm-snk-1]")

	rotated := withRefs(s, "itm-snk-1-b-url", "itm-snk-1-b")
	rotated.Version = 2

	err = h.Subscriptions.PutSink(
		t.Context(),
		rotated,
		[]notify.SealedSecret{secret(t.Context(), s, "itm-snk-1-b-url"), secret(t.Context(), s, "itm-snk-1-b")},
		fence,
		manage(),
	)
	if err != nil {
		t.Fatalf("PutSink with new refs: %v", err)
	}

	checkSecrets(t, h, "[key of itm-snk-1-b-url key of itm-snk-1-b]")

	back := withRefs(s, "itm-snk-1-url", "itm-snk-1")
	back.Version = 3

	for _, secrets := range [][]notify.SealedSecret{{secret(t.Context(), s, "itm-snk-1")}, nil} {
		err = h.Subscriptions.PutSink(t.Context(), back, secrets, fence, manage())
		if !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("PutSink back to a dropped ref with %d new values: err = %v, want ErrInvalid", len(secrets), err)
		}
	}

	if err = h.Subscriptions.DeleteSink(t.Context(), "snk-1", fence, manage()); err != nil {
		t.Fatalf("DeleteSink: %v", err)
	}

	again := withRefs(sink("snk-1", shop), "itm-snk-1-b-url", "itm-snk-1-b")
	err = h.Subscriptions.PutSink(t.Context(), again, fresh(t.Context(), again), fence, manage())
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("PutSink of a new sink with a ref of a deleted sink: err = %v, want ErrInvalid", err)
	}

	for _, scope := range []namespace.Name{shop, other} {
		_, secretsErr := h.Subscriptions.SinkSecrets(t.Context(), scopeFor(scope), "snk-1")
		if !errors.Is(secretsErr, notify.ErrNotFound) {
			t.Fatalf("SinkSecrets of a deleted sink in %s: err = %v, want ErrNotFound", scope, secretsErr)
		}
	}
}

// withRefs returns s with the secret refs refs.
func withRefs(s notify.Sink, refs ...string) notify.Sink {
	s.SecretRefs = refs

	return s
}

// checkSecrets checks the values of the secret items of the sink snk-1
// in shop, opened with the sealer of the suite, and that another scope
// reads none.
func checkSecrets(t *testing.T, h Harness, want string) {
	t.Helper()

	got, err := h.Subscriptions.SinkSecrets(t.Context(), scopeFor(shop), "snk-1")
	if err != nil {
		t.Fatalf("SinkSecrets: %v", err)
	}

	s := withRefs(sink("snk-1", shop))
	for _, g := range got {
		s.SecretRefs = append(s.SecretRefs, g.Ref())
	}

	values, err := suiteSealer().Open(t.Context(), s, got)
	if err != nil {
		t.Fatalf("Open the values of SinkSecrets: %v", err)
	}

	if fmt.Sprintf("%s", values) != want {
		t.Fatalf("SinkSecrets = %s, want %s", values, want)
	}

	_, otherErr := h.Subscriptions.SinkSecrets(t.Context(), scopeFor(other), "snk-1")
	if !errors.Is(otherErr, notify.ErrNotFound) {
		t.Fatalf("SinkSecrets of another scope: err = %v, want ErrNotFound", otherErr)
	}
}

// testKeyRotationKeepsSending checks that a second signing key, and then a
// delete of the first, suspends no subscription, skips no pending delivery and
// keeps the claim of a delivery, and that each write leaves the values of the
// refs that the sink names, in their order.
func testKeyRotationKeepsSending(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()), delivery("dlv-2", "ntf-2", now()))

	held := claim(t, h, fence, now(), 1)
	if len(held) != 1 {
		t.Fatalf("Claim = %s, want one", ids(held))
	}

	s := sink("snk-1", shop)
	url, first, second := s.SecretRefs[0], s.SecretRefs[1], "itm-snk-1-second"

	steps := []struct {
		name string
		refs []string
	}{
		{"with a second key", []string{url, first, second}},
		{"with the second key only", []string{url, second}},
	}

	for i, step := range steps {
		s.Version, s.SecretRefs = int64(i)+1, step.refs

		var added []notify.SealedSecret
		if i == 0 {
			added = []notify.SealedSecret{secret(t.Context(), s, second)}
		}

		if err := h.Subscriptions.PutSink(t.Context(), s, added, fence, manage()); err != nil {
			t.Fatalf("PutSink %s: %v", step.name, err)
		}

		if got := subscriptionOf(t, h, "sub-1"); got.State != notify.SubscriptionStateActive || got.Version != 1 {
			t.Fatalf("subscription after a sink %s = %+v, want active at version 1", step.name, got)
		}

		sealed, err := h.Subscriptions.SinkSecrets(t.Context(), scopeFor(shop), s.ID)
		if err != nil || !slices.Equal(refsOf(sealed), step.refs) {
			t.Fatalf("secrets of a sink %s = %v (%v), want %v", step.name, refsOf(sealed), err, step.refs)
		}
	}

	if got := states(history(t, h, shop)); got != "[dlv-1=pending dlv-2=pending]" {
		t.Fatalf("deliveries after the rotation = %s, want both pending", got)
	}

	if err := h.Deliveries.Record(t.Context(), fence, attempt(held[0], now())); err != nil {
		t.Fatalf("Record of a claim from before the rotation: %v", err)
	}
}

// refsOf returns the refs of the sealed items, in order.
func refsOf(sealed []notify.SealedSecret) []string {
	out := make([]string, 0, len(sealed))
	for i := range sealed {
		out = append(out, sealed[i].Ref())
	}

	return out
}

// testChatTokenChangeSuspends checks that a new access token of a chat sink
// suspends the subscriptions of the sink and skips their pending deliveries: a
// token names the account that the messages go to.
func testChatTokenChangeSuspends(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	chat := withRefs(chatSink("snk-1"), "itm-chat-url", "itm-chat-token")

	if err := h.Subscriptions.PutSink(t.Context(), chat, fresh(t.Context(), chat), fence, manage()); err != nil {
		t.Fatalf("PutSink: %v", err)
	}

	if err := h.Subscriptions.PutSubscription(t.Context(), subscription("snk-1"), fence, manage()); err != nil {
		t.Fatalf("PutSubscription: %v", err)
	}

	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	next := withRefs(chat, "itm-chat-url", "itm-chat-token-2")
	next.Version = 1

	err := h.Subscriptions.PutSink(
		t.Context(),
		next,
		[]notify.SealedSecret{secret(t.Context(), next, "itm-chat-token-2")},
		fence,
		manage(),
	)
	if err != nil {
		t.Fatalf("PutSink with a new access token: %v", err)
	}

	if s := subscriptionOf(t, h, "sub-1"); s.State != notify.SubscriptionStateSuspended {
		t.Fatalf("subscription after a new access token is %s, want suspended", s.State)
	}

	if got := states(history(t, h, shop)); got != "[dlv-1=skipped]" {
		t.Fatalf("deliveries after a new access token = %s, want skipped", got)
	}

	rows, err := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10)
	if err != nil {
		t.Fatalf("After: %v", err)
	}

	for i := range rows {
		if rows[i].Type == notify.SigningKeyChanged {
			t.Fatalf("a new access token gave the notice %+v, want none: it is no signing key", rows[i])
		}
	}
}

// testSigningKeyNotice checks that each change of the signing keys of a sink
// appends one notice for the administrators that names the key by its ID, and
// that a create, a new name and a refused change append none.
func testSigningKeyNotice(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	putSink(t, h, fence)

	s := sink("snk-1", shop)
	url, first, second := s.SecretRefs[0], s.SecretRefs[1], "itm-snk-1-second"
	three := withRefs(s, url, first, second)

	stale := three
	stale.Version = 7

	err := h.Subscriptions.PutSink(
		t.Context(), stale, []notify.SealedSecret{secret(t.Context(), stale, second)}, fence, manageBy("dave"),
	)
	if !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("PutSink at a stale version = %v, want ErrConflict", err)
	}

	steps := []struct {
		name  string
		refs  []string
		added []string
		want  map[string]string
	}{
		{"a new name", []string{url, first}, nil, nil},
		{
			"a second key",
			[]string{url, first, second},
			[]string{second},
			map[string]string{"sink": "snk-1", "signing-key.added": second},
		},
		{
			"a deleted key",
			[]string{url, second},
			nil,
			map[string]string{"sink": "snk-1", "signing-key.deleted": first},
		},
	}

	seen := 0

	for i, step := range steps {
		next := withRefs(s, step.refs...)
		next.Version, next.Name = int64(i)+1, "Ops team"

		var sealed []notify.SealedSecret
		for _, ref := range step.added {
			sealed = append(sealed, secret(t.Context(), next, ref))
		}

		if err = h.Subscriptions.PutSink(t.Context(), next, sealed, fence, manageBy("dave")); err != nil {
			t.Fatalf("PutSink with %s: %v", step.name, err)
		}

		if step.want != nil {
			seen++
		}

		got, readErr := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10)
		if readErr != nil || len(got) != seen {
			t.Fatalf("notifications after %s = %d (%v), want %d", step.name, len(got), readErr, seen)
		}

		if step.want != nil {
			checkKeyNotice(t, got[seen-1], step.want)
		}
	}
}

// checkKeyNotice checks that n is the notice of a change of a signing key by
// dave with the attributes want, for the administrators of shop only.
func checkKeyNotice(t *testing.T, n notify.Notification, want map[string]string) {
	t.Helper()

	admins := []notify.Recipient{{Principal: "", Group: "", Admins: true}}
	if n.Type != notify.SigningKeyChanged || n.Subject != "dave" || n.ObjectID != "snk-1" ||
		n.Object != notify.NotificationsObject(scopeOfShop()) || !maps.Equal(n.Attributes, want) ||
		!slices.Equal(n.Recipients, admins) {
		t.Fatalf("notice = %+v, want sink.signing-key-changed by dave with %v for the administrators", n, want)
	}
}

// testKeyAndURLChangeSuspends checks that a change of a signing key gives no
// cover to a new URL in the same write: the store suspends and skips.
func testKeyAndURLChangeSuspends(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	next := withRefs(sink("snk-1", shop), "itm-new-url", "itm-new-key")
	next.Version = 1

	if err := h.Subscriptions.PutSink(t.Context(), next, fresh(t.Context(), next), fence, manage()); err != nil {
		t.Fatalf("PutSink: %v", err)
	}

	if s := subscriptionOf(t, h, "sub-1"); s.State != notify.SubscriptionStateSuspended {
		t.Fatalf("subscription after a new URL and key is %s, want suspended", s.State)
	}

	if got := states(history(t, h, shop)); got != "[dlv-1=skipped]" {
		t.Fatalf("deliveries after a new URL and key = %s, want skipped", got)
	}
}
