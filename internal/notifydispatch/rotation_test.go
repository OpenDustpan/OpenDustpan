package notifydispatch_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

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

	return s.notifStore.Sinks(ctx, scope) //nolint:wrapcheck // The double passes the error of the store.
}

func (s *rotatingStore) SinkSecrets(
	ctx context.Context, scope notify.Scope, id string,
) ([]notify.SealedSecret, error) {
	var err error

	s.once.Do(func() { err = s.rotate(); s.rotated.Store(true) })

	if err != nil {
		return nil, fmt.Errorf("rotate: %w", err)
	}

	return s.notifStore.SinkSecrets(ctx, scope, id) //nolint:wrapcheck // The double passes the error of the store.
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
		rotate: func() error {
			s := r.sink("snk-1")
			s.Version, s.SecretRefs = 1, append(s.SecretRefs, "itm-second")

			sealed, err := testSealer().Seal(t.Context(), s, []notify.SinkSecret{{Ref: "itm-second", Value: []byte("key-2")}})
			if err != nil {
				return fmt.Errorf("seal: %w", err)
			}

			return inner.PutSink(t.Context(), s, sealed, r.fence, r.entry()) //nolint:wrapcheck // The test prints it.
		},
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
