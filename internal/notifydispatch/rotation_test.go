package notifydispatch_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/notify"
)

// changingStore changes the database one time, just before the read of a claim:
// after the access check of an attempt and before its send.
type changingStore struct {
	notifStore

	once   sync.Once
	change func() error
	// err, when set, is the error of each read of a claim.
	err error
}

func (s *changingStore) ReadClaim(
	ctx context.Context, scope notify.Scope, d notify.Delivery, now time.Time,
) (notify.Sink, []notify.SealedSecret, error) {
	var (
		none notify.Sink
		err  error
	)

	s.once.Do(func() { err = s.change() })

	if err != nil {
		return none, nil, fmt.Errorf("change the database: %w", err)
	}

	if s.err != nil {
		return none, nil, s.err
	}

	sink, sealed, err := s.notifStore.ReadClaim(ctx, scope, d, now)
	if err != nil {
		return none, nil, fmt.Errorf("the store of the double: %w", err)
	}

	return sink, sealed, nil
}

// changeBeforeSend runs one round of r with change just before the send, and
// returns the messages of ntf-1 that the sender got.
func changeBeforeSend(r *rig, change func() error, readErr error) []notify.Message {
	r.t.Helper()

	rec := newRecorder()
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})

	inner := r.st
	r.st = &changingStore{notifStore: inner, once: sync.Once{}, change: change, err: readErr}
	r.tryRun(r.dispatcher())
	r.st = inner

	var out []notify.Message

	all := rec.all()
	for i := range all {
		if all[i].Notification.ID == "ntf-1" {
			out = append(out, all[i])
		}
	}

	return out
}

// onEachStore runs the test with a rig on SQLite and with a rig on PostgreSQL.
func onEachStore(t *testing.T, test func(r *rig)) {
	t.Helper()

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		test(newRig(t))
	})

	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		test(newPostgresRig(t))
	})
}

// TestANewURLDuringASendSendsNothing proves that a delivery that was routed to
// the old URL never goes to the new one, when the URL changes after the access
// check of the attempt, also when the creator approves the new URL at once.
//
// Removal test: read the sink with no check of the claim, and the row with the
// approval fails.
func TestANewURLDuringASendSendsNothing(t *testing.T) {
	t.Parallel()

	for name, approve := range map[string]bool{"the URL changes": false, "the creator approves the new URL": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			onEachStore(t, func(r *rig) {
				r.seed()

				got := changeBeforeSend(r, func() error {
					r.newURL()

					if approve {
						r.setState(notify.SubscriptionStateActive, "")
					}

					return nil
				}, nil)
				if len(got) != 0 {
					r.t.Fatalf("the sender got %d messages, the first to %s; want none", len(got), got[0].Sink.Target)
				}

				hist := r.history("sub-1")
				if i := slices.IndexFunc(hist, isNtf1); i < 0 || hist[i].State != notify.DeliverySkipped {
					r.t.Fatalf("History = %+v, want the delivery of ntf-1 skipped", hist)
				}
			})
		})
	}
}

func isNtf1(d notify.Delivery) bool { return d.Notification == "ntf-1" }

// TestARotationDuringASendUsesTheNewKeys proves that a change of only the
// signing keys keeps the delivery: the send goes out with the new keys, and the
// subscription stays active.
func TestARotationDuringASendUsesTheNewKeys(t *testing.T) {
	t.Parallel()

	onEachStore(t, func(r *rig) {
		r.seed()

		got := changeBeforeSend(r, r.addKey, nil)
		if len(got) != 1 || !slices.Contains(got[0].Sink.SecretRefs, "itm-second") || len(got[0].Secrets) != 2 {
			r.t.Fatalf("messages = %d, want one with both keys", len(got))
		}

		if s := r.stored("sub-1"); s.State != notify.SubscriptionStateActive {
			r.t.Fatalf("subscription = %+v, want active", s)
		}
	})
}

// TestASubscriptionThatStopsDuringASendSendsNothing proves that the send checks
// the subscription again.
//
// Removal test: drop the check of the subscription in ReadClaim, and this
// test fails.
func TestASubscriptionThatStopsDuringASendSendsNothing(t *testing.T) {
	t.Parallel()

	onEachStore(t, func(r *rig) {
		r.seed()

		got := changeBeforeSend(r, func() error {
			r.setState(notify.SubscriptionStateSuspended, "a person stopped it")

			return nil
		}, nil)

		hist := r.history("sub-1")
		if len(got) != 0 || len(hist) != 1 || hist[0].State != notify.DeliverySkipped {
			r.t.Fatalf("%d messages and History = %+v, want none and a skipped delivery", len(got), hist)
		}
	})
}

// errClaimRead is a short fault of the database.
var errClaimRead = errors.New("the database does not answer")

// TestAFailedReadOfAClaimRetries proves that a read error decides nothing: the
// delivery stays pending for the next attempt.
func TestAFailedReadOfAClaimRetries(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()

	got := changeBeforeSend(r, func() error { return nil }, errClaimRead)

	hist := r.history("sub-1")
	if len(got) != 0 || len(hist) != 1 || hist[0].State != notify.DeliveryPending || hist[0].Attempts != 1 {
		t.Fatalf("%d messages and History = %+v, want none and a pending delivery", len(got), hist)
	}
}

// TestTheReadOfAClaimAndTheSuspend proves which errors of the read count as a
// failure of the subscription. An attempt whose claim ended is no failure of the
// receiver, so a subscription that failed for a day stays active after it. An
// attempt that cannot read or use the sink counts as each failed attempt does.
func TestTheReadOfAClaimAndTheSuspend(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		readErr error
		want    notify.SubscriptionState
	}{
		"the claim ended":          {notify.ErrConflict, notify.SubscriptionStateActive},
		"the delivery is gone":     {notify.ErrNotFound, notify.SubscriptionStateActive},
		"the sink is gone":         {notify.ErrPermanent, notify.SubscriptionStateSuspended},
		"a sink that nobody reads": {errClaimRead, notify.SubscriptionStateSuspended},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.seed()
			r.senders = webhookSenders(fakeSender{err: notify.ErrTemporary, rec: nil})
			r.runOnce()
			r.now = r.now.Add(notify.SuspendAfter + time.Hour)

			changeBeforeSend(r, func() error { return nil }, tc.readErr)

			if got := r.stored("sub-1"); got.State != tc.want {
				t.Fatalf("subscription = %+v, want %s", got, tc.want)
			}
		})
	}
}

// goneStore holds no sink for a claim, as after the delete of a sink.
type goneStore struct{ notifStore }

func (s goneStore) ReadClaim(
	ctx context.Context, scope notify.Scope, d notify.Delivery, now time.Time,
) (notify.Sink, []notify.SealedSecret, error) {
	var none notify.Sink

	if _, _, err := s.notifStore.ReadClaim(ctx, scope, d, now); err != nil {
		return none, nil, fmt.Errorf("the store of the double: %w", err)
	}

	return none, nil, notify.ErrPermanent
}

// TestADeletedSinkAbandons proves that a delivery whose sink is gone does not
// retry.
func TestADeletedSinkAbandons(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.st = goneStore{notifStore: r.st}
	r.tryRun(r.dispatcher())

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliveryAbandoned {
		t.Fatalf("History = %+v, want one abandoned delivery", hist)
	}
}

// keySender keeps a copy of the signing keys of each send, because the
// dispatcher clears them after it.
type keySender struct {
	err  error
	keys *[]string
}

func (keySender) Kind() notify.SinkKind { return notify.SinkWebhook }

func (s keySender) Send(_ context.Context, m notify.Message) error {
	// The notices of the key changes go to the same sink.
	if m.Notification.ID != "ntf-1" {
		return nil
	}

	names := make([]string, 0, len(m.Secrets))
	for _, k := range m.Secrets {
		names = append(names, string(k))
	}

	*s.keys = append(*s.keys, strings.Join(names, "+"))

	return s.err
}

// TestAPendingDeliveryUsesTheActiveKeys proves that each attempt of a delivery
// that waits signs with the keys that the sink has at that time, so no attempt
// uses a deleted key.
func TestAPendingDeliveryUsesTheActiveKeys(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()

	var used []string

	attempt := func(err error) {
		r.senders = webhookSenders(keySender{err: err, keys: &used})
		r.runOnce()
		r.now = r.now.Add(notify.RetryWait(len(used)) + time.Second)
	}

	s := r.sink("snk-1")
	url, first := s.SecretRefs[0], s.SecretRefs[1]

	put := func(version int64, refs []string, added ...notify.SinkSecret) {
		s.Version, s.SecretRefs = version, refs

		sealed, err := testSealer().Seal(t.Context(), s, added)
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}

		if err = r.st.PutSink(t.Context(), s, sealed, r.fence, r.entry()); err != nil {
			t.Fatalf("PutSink: %v", err)
		}
	}

	attempt(notify.ErrTemporary)
	put(1, []string{url, first, "itm-second"}, notify.SinkSecret{Ref: "itm-second", Value: []byte("key-2")})
	attempt(notify.ErrTemporary)
	put(2, []string{url, "itm-second"})
	attempt(nil)

	if want := []string{"key", "key+key-2", "key-2"}; !slices.Equal(used, want) {
		t.Fatalf("keys of the attempts = %v, want %v", used, want)
	}

	if hist := r.history("sub-1"); len(hist) != 3 {
		t.Fatalf("History = %+v, want the message and the two notices", hist)
	}
}

// newURL gives the sink snk-1 a new URL. The change suspends its subscriptions
// and skips their pending deliveries.
func (r *rig) newURL() {
	r.t.Helper()

	s := r.sink("snk-1")
	s.Version, s.SecretRefs = 1, []string{"itm-new-url", s.SecretRefs[1]}

	sealed, err := testSealer().Seal(r.t.Context(), s, []notify.SinkSecret{
		{Ref: "itm-new-url", Value: []byte("https://hooks.example.com/another")},
	})
	if err != nil {
		r.t.Errorf("Seal: %v", err)

		return
	}

	if err = r.st.PutSink(r.t.Context(), s, sealed, r.fence, r.entry()); err != nil {
		r.t.Errorf("PutSink with a new URL: %v", err)
	}
}

// stored returns the stored subscription id.
func (r *rig) stored(id string) notify.Subscription {
	r.t.Helper()

	var none notify.Subscription

	subs, err := r.st.Subscriptions(r.t.Context(), r.scope)
	if err != nil {
		r.t.Errorf("Subscriptions: %v", err)
	}

	for i := range subs {
		if subs[i].ID == id {
			return subs[i]
		}
	}

	r.t.Errorf("no subscription %s", id)

	return none
}

// setState writes the state and the reason of the subscription sub-1.
func (r *rig) setState(state notify.SubscriptionState, reason string) {
	r.t.Helper()

	sub := r.stored("sub-1")
	sub.State, sub.Reason = state, reason

	if err := r.st.PutSubscription(r.t.Context(), sub, r.fence, r.entry()); err != nil {
		r.t.Errorf("PutSubscription: %v", err)
	}
}

// addKey adds the signing key key-2 to the sink snk-1.
func (r *rig) addKey() error {
	s := r.sink("snk-1")
	s.Version, s.SecretRefs = 1, append(s.SecretRefs, "itm-second")

	sealed, err := testSealer().Seal(r.t.Context(), s, []notify.SinkSecret{{Ref: "itm-second", Value: []byte("key-2")}})
	if err != nil {
		return fmt.Errorf("seal: %w", err)
	}

	if err = r.st.PutSink(r.t.Context(), s, sealed, r.fence, r.entry()); err != nil {
		return fmt.Errorf("put the sink: %w", err)
	}

	return nil
}
