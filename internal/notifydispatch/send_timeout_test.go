package notifydispatch_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/sinks"
)

// deadlineSender records the deadline that the dispatcher gives the context of
// a send. A sender with no deadline fails the send, so a test never waits on a
// send that nothing ends.
type deadlineSender struct {
	mu       sync.Mutex
	deadline time.Time
	has      bool
	called   bool
}

func (*deadlineSender) Kind() notify.SinkKind { return notify.SinkWebhook }

func (s *deadlineSender) Send(ctx context.Context, _ notify.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.called = true
	s.deadline, s.has = ctx.Deadline()

	return temporaryFailure(errDown)
}

// TestSendHasADeadline proves that the context of a send ends at sinks.SendTimeout:
// a sender that blocks until its context is done is stopped by the deadline,
// and the delivery waits for its retry. Layer: the dispatcher. This is a
// defense-in-depth layer: the webhook client has its own timeout too, and this
// deadline does not rely on it, so a sender with no timeout cannot hold the
// group of its sink until the lease ends. Change WithTimeout to WithCancel in
// deliver and this test fails.
func TestSendHasADeadline(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()

	sender := &deadlineSender{mu: sync.Mutex{}, deadline: time.Time{}, has: false, called: false}
	r.senders = webhookSenders(sender)

	r.tryRun(r.dispatcher())

	sender.mu.Lock()
	defer sender.mu.Unlock()

	if !sender.called {
		t.Fatal("the sender was not called")
	}

	if !sender.has {
		t.Fatal("the context of the send has no deadline, want one at sinks.SendTimeout")
	}

	if left := time.Until(sender.deadline); left <= 0 || left > sinks.SendTimeout ||
		left < sinks.SendTimeout-5*time.Second {
		t.Fatalf("deadline of the send in %v, want a little under %v", left, sinks.SendTimeout)
	}

	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryPending || hist[0].LastError != notify.ClassTemporary {
		t.Fatalf("History = %+v, want one pending delivery with a temporary error", hist)
	}
}
