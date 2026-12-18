package dustpan

import (
	"context"
	"fmt"
	"sync"

	"opendustpan.org/opendustpan/internal/notifydispatch"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// WithNotifyReader sets the Reader of the notification dispatcher.
func WithNotifyReader(r notify.Reader) Option {
	return func(o *settings) { o.sinks.reader = r }
}

// dustpanFencer gives the fence of a scope.
type dustpanFencer struct {
	namespaces *namespace.Service
}

func (f dustpanFencer) Fence(ctx context.Context, scope notify.Scope) (namespace.Fence, error) {
	var none namespace.Fence
	if scope.IsServer() {
		return none, nil
	}

	ns, err := f.namespaces.WritableHere(ctx, scope.Name())
	if err != nil {
		return none, fmt.Errorf("namespace %s: %w", scope.Name(), err)
	}

	return ns.Fence(), nil
}

// newNotifyDispatcher builds the notification dispatcher with the same
// senders as the test route. It returns an error that names the missing
// Reader when no Reader is set.
func newNotifyDispatcher(cfg *settings, svc services) (*notifydispatch.Dispatcher, error) {
	store, ok := cfg.sinks.store.(notify.Subscriptions)
	if !ok {
		return nil, fmt.Errorf("sink store keeps no subscriptions: %w", ErrMissingOption)
	}
	outbox, ok := cfg.sinks.store.(notify.Outbox)
	if !ok {
		return nil, fmt.Errorf("sink store keeps no outbox: %w", ErrMissingOption)
	}
	deliveries, ok := cfg.sinks.store.(notify.Deliveries)
	if !ok {
		return nil, fmt.Errorf("sink store keeps no deliveries: %w", ErrMissingOption)
	}
	fetcher, ok := cfg.sinks.store.(notify.Fetcher)
	if !ok {
		return nil, fmt.Errorf("sink store keeps no fetcher: %w", ErrMissingOption)
	}
	if err := resolveFilterObjects(cfg); err != nil {
		return nil, err
	}
	if cfg.sinks.reader == nil {
		return nil, fmt.Errorf("notify dispatcher needs a Reader: %w", ErrMissingOption)
	}
	senders := map[notify.SinkKind]notify.Sender{}
	for _, s := range sinkSenders(cfg) {
		senders[s.Kind()] = s
	}
	sealer := notify.SinkSealer{Namespaces: svc.secrets, Installation: nil}
	return notifydispatch.New(notifydispatch.Config{
		Outbox:        outbox,
		Subscriptions: store,
		Deliveries:    deliveries,
		Fetcher:       fetcher,
		Reader:        cfg.sinks.reader,
		Objects:       cfg.sinks.objects,
		Fencer:        dustpanFencer{namespaces: svc.namespaces},
		Sealer:        sealer,
		Senders:       senders,
		Ports:         cfg.sinks.ports,
		Actor:         "@server",
		Now:           cfg.now,
		Logger:        cfg.logger,
	})
}

// notifyRunner is what the server needs from the notification dispatcher.
type notifyRunner interface {
	Run(ctx context.Context)
}

// startNotifyDispatcher runs the dispatcher on sweeps until ctx ends.
func (s *Server) startNotifyDispatcher(ctx context.Context, sweeps *sync.WaitGroup) {
	if s.notifyDispatcher == nil {
		return
	}

	sweeps.Go(func() { s.notifyDispatcher.Run(ctx) })
}
