package notifydispatch_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/notify"
)

// rotatingStore rotates the signing key of the sink one time, between the read
// of the sink and the read of its secrets.
type rotatingStore struct {
	notifStore

	once   sync.Once
	rotate func() error
	// readErr, when set, is the error of each read of the sinks after the
	// rotation.
	readErr error
	rotated atomic.Bool
}

func (s *rotatingStore) Sinks(ctx context.Context, scope notify.Scope) ([]notify.Sink, error) {
	if s.readErr != nil && s.rotated.Load() {
		return nil, s.readErr
	}

	list, err := s.notifStore.Sinks(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("the store of the double: %w", err)
	}

	return list, nil
}

func (s *rotatingStore) SinkSecrets(
	ctx context.Context, scope notify.Scope, id string,
) ([]notify.SealedSecret, error) {
	var err error

	s.once.Do(func() { err = s.rotate(); s.rotated.Store(true) })

	if err != nil {
		return nil, fmt.Errorf("rotate: %w", err)
	}

	sealed, err := s.notifStore.SinkSecrets(ctx, scope, id)
	if err != nil {
		return nil, fmt.Errorf("the store of the double: %w", err)
	}

	return sealed, nil
}

// errSinkRead is a short fault of the database.
var errSinkRead = errors.New("the database does not answer")

// TestRotationDuringASendKeepsTheDelivery proves that a rotation of the
// signing keys between the two reads of a send does not abandon the delivery:
// it stays pending for the next attempt, also when the check for the change
// cannot read the sink.
func TestRotationDuringASendKeepsTheDelivery(t *testing.T) {
	t.Parallel()

	for name, readErr := range map[string]error{"the check reads the sink": nil, "the check cannot read": errSinkRead} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkRotationDuringASend(t, readErr)
		})
	}
}

func checkRotationDuringASend(t *testing.T, readErr error) {
	t.Helper()

	r := newRig(t)
	r.seed()

	rec := newRecorder()
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})

	inner := r.st
	r.st = &rotatingStore{
		notifStore: inner,
		once:       sync.Once{},
		readErr:    readErr,
		rotated:    atomic.Bool{},
		rotate:     func() error { return r.addKey(inner) },
	}

	r.tryRun(r.dispatcher())

	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryPending || hist[0].Attempts != 1 {
		t.Fatalf("History = %+v, want one delivery that stays pending", hist)
	}

	if got := len(rec.all()); got != 0 {
		t.Fatalf("the sender got %d messages, want none before the next attempt", got)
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

// TestARotationDuringASendSuspendsNothing proves that an attempt that a
// rotation overtook is no failure of the receiver: a subscription whose
// deliveries failed for a day stays active after it. When the server cannot
// read the sink again, it does not know about the rotation, so the attempt
// counts as each failed attempt does.
func TestARotationDuringASendSuspendsNothing(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		readErr error
		want    notify.SubscriptionState
	}{
		"a rotation":               {nil, notify.SubscriptionStateActive},
		"a sink that nobody reads": {errSinkRead, notify.SubscriptionStateSuspended},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.seed()
			r.senders = webhookSenders(fakeSender{err: notify.ErrTemporary, rec: nil})
			r.runOnce()
			r.now = r.now.Add(notify.SuspendAfter + time.Hour)

			inner := r.st
			r.st = &rotatingStore{
				notifStore: inner, once: sync.Once{}, readErr: tc.readErr, rotated: atomic.Bool{},
				rotate: func() error { return r.addKey(inner) },
			}
			r.tryRun(r.dispatcher())

			subs, err := inner.Subscriptions(t.Context(), r.scope)
			if err != nil || len(subs) != 1 || subs[0].State != tc.want {
				t.Fatalf("subscriptions = %+v (%v), want one that is %s", subs, err, tc.want)
			}
		})
	}
}

// TestADeletedSinkDuringASendAbandons proves that a delivery whose sink is gone
// between the two reads does not retry.
func TestADeletedSinkDuringASendAbandons(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	inner := r.st
	r.st = &rotatingStore{
		notifStore: goneStore{
			notifStore: inner,
		},
		once:    sync.Once{},
		readErr: notify.ErrNotFound,
		rotated: atomic.Bool{},
		rotate:  func() error { return nil },
	}
	r.tryRun(r.dispatcher())
	r.st = inner

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliveryAbandoned {
		t.Fatalf("History = %+v, want one abandoned delivery", hist)
	}
}

// goneStore holds no secret item, as after the delete of a sink.
type goneStore struct{ notifStore }

func (goneStore) SinkSecrets(context.Context, notify.Scope, string) ([]notify.SealedSecret, error) {
	return nil, nil
}

// addKey adds the signing key key-2 to the sink snk-1 in st.
func (r *rig) addKey(st notifStore) error {
	s := r.sink("snk-1")
	s.Version, s.SecretRefs = 1, append(s.SecretRefs, "itm-second")

	sealed, err := testSealer().Seal(r.t.Context(), s, []notify.SinkSecret{{Ref: "itm-second", Value: []byte("key-2")}})
	if err != nil {
		return fmt.Errorf("seal: %w", err)
	}

	if err = st.PutSink(r.t.Context(), s, sealed, r.fence, r.entry()); err != nil {
		return fmt.Errorf("put the sink: %w", err)
	}

	return nil
}
