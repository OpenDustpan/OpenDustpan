package notifydispatch_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/notifydispatch"
	"opendustpan.org/opendustpan/pkg/notify"
)

// blockingSender blocks in Send until its context ends, and tells the test
// when the first send starts.
type blockingSender struct {
	started  chan struct{}
	once     *sync.Once
	finished bool
}

func (blockingSender) Kind() notify.SinkKind { return notify.SinkWebhook }

func (b blockingSender) Send(ctx context.Context, _ notify.Message) error {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()

	if b.finished {
		return nil
	}

	return fmt.Errorf("send stopped: %w: %w", notify.ErrTemporary, ctx.Err())
}

func cancelDuringSend(t *testing.T, finished bool) *rig {
	t.Helper()
	r := newRig(t)
	r.seed()
	started := make(chan struct{})
	r.senders = webhookSenders(blockingSender{started: started, once: &sync.Once{}, finished: finished})
	d := r.dispatcher()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.Run(ctx)
	}()
	// Wait for the send itself, then cancel: Run must return.
	<-started
	cancel()
	<-done

	return r
}

func TestRunCancelAfterSuccess(t *testing.T) {
	t.Parallel()
	r := cancelDuringSend(t, true)
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryDone || hist[0].Attempts != 1 {
		t.Fatalf("History after cancel = %+v, want one successful attempt", hist)
	}
}

func TestRunCancel(t *testing.T) {
	t.Parallel()
	r := cancelDuringSend(t, false)

	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryPending || hist[0].Attempts != 0 || hist[0].LastError != "" {
		t.Fatalf("History after cancel = %+v, want pending with no attempt", hist)
	}

	r.now = r.now.Add(notifydispatch.ClaimLease)
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.runOnce()
	after := r.history("sub-1")
	if len(after) != 1 || after[0].ID != hist[0].ID || after[0].State != notify.DeliveryDone || after[0].Attempts != 1 {
		t.Fatalf("History after lease expiry = %+v, want the same delivery with one successful attempt", after)
	}
}
