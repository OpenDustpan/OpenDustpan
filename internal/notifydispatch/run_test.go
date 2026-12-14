package notifydispatch_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
)

// blockingSender blocks in Send until its context ends, and tells the test
// when the first send starts.
type blockingSender struct {
	started chan struct{}
	once    *sync.Once
}

func (blockingSender) Kind() notify.SinkKind { return notify.SinkWebhook }

func (b blockingSender) Send(ctx context.Context, _ notify.Message) error {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()

	return fmt.Errorf("send stopped: %w", ctx.Err())
}

func TestRunCancel(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	started := make(chan struct{})
	r.senders = webhookSenders(blockingSender{started: started, once: &sync.Once{}})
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
}
