package dustpan

import (
	"fmt"
	"net/http"
	"slices"

	notificationsapi "opendustpan.org/opendustpan/internal/api/notifications"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/subscriptionsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/chat"
	"opendustpan.org/opendustpan/pkg/notify/chat/matrix"
	"opendustpan.org/opendustpan/pkg/notify/chat/mattermost"
	"opendustpan.org/opendustpan/pkg/notify/chat/slack"
	"opendustpan.org/opendustpan/pkg/notify/chat/teams"
	"opendustpan.org/opendustpan/pkg/notify/sinks"
	"opendustpan.org/opendustpan/pkg/notify/webhook"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// sinkSettings holds the options of the notification sinks.
type sinkSettings struct {
	webhookFactory func(tlspolicy.Policy, egress.Ports) notify.Sender
	store          notify.SinkStore
	senders        []notify.Sender
	ports          egress.Ports
	reader         notify.Reader
	objects        notify.FilterObjects
}

func defaultSinkSettings() sinkSettings {
	return sinkSettings{
		webhookFactory: func(policy tlspolicy.Policy, ports egress.Ports) notify.Sender {
			return webhook.New(policy, webhook.WithPorts(ports))
		},
		store:   nil,
		senders: nil,
		ports:   egress.Ports{},
		reader:  nil,
		objects: nil,
	}
}

// WithFilterObjects sets the reader of the units and the collections that a
// notification filter names by their stable IDs. The subscription routes use
// it to check each ID of a filter, and the dispatcher uses it to match a
// notification of a unit. Without the option, the server uses the sink store
// of WithSinkStore when that store implements notify.FilterObjects, as both
// built-in stores do, and refuses to start the subscription routes otherwise.
func WithFilterObjects(objects notify.FilterObjects) Option {
	return func(o *settings) { o.sinks.objects = objects }
}

// resolveFilterObjects sets the reader of the units of a notification filter
// to the sink store when WithFilterObjects gave none and the sink store
// implements notify.FilterObjects. It returns ErrMissingOption when neither
// gives one.
func resolveFilterObjects(cfg *settings) error {
	if cfg.sinks.objects != nil {
		return nil
	}

	objects, ok := cfg.sinks.store.(notify.FilterObjects)
	if !ok {
		return fmt.Errorf("no reader of the units of a notification filter: %w", ErrMissingOption)
	}

	cfg.sinks.objects = objects

	return nil
}

// WithSinkStore sets the store of notification sinks. With it, and with a
// namespace store that keeps audit entries, the server serves the sink routes
// under /api/dustpan/v1/namespaces/{namespace}/sinks, the subscription and
// delivery routes beside them, and the test route of a
// sink sends one fixed message through the sender of its kind. The server
// seals the secret items of a sink with the data key of the namespace. Without
// the option, the server serves no sink route.
func WithSinkStore(st notify.SinkStore) Option {
	return func(o *settings) { o.sinks.store = st }
}

// WithSinkSenders adds senders for the test route of a sink, one for each sink
// kind. A sender replaces the built-in sender of its kind. The server has the
// signed webhook sender and the chat sender for Slack, Mattermost, Teams and Matrix
// built in, so a caller needs this option for a test double of one of them, or for a kind that has
// no built-in sender yet.
func WithSinkSenders(senders ...notify.Sender) Option {
	return func(o *settings) { o.sinks.senders = append(o.sinks.senders, senders...) }
}

// WithSinkPorts sets the ports that a notification sink may send to, as an
// egress.Ports value. Without the option, a sink sends to the port 443 only.
// The server checks the port when a person saves a sink, before each test,
// and in the built-in webhook sender before each send.
func WithSinkPorts(p egress.Ports) Option {
	return func(o *settings) { o.sinks.ports = p }
}

// sinkSenders returns the senders of the test route: the built-in signed
// webhook sender and the built-in chat sender (Slack, Mattermost, Teams and Matrix),
// unless a sender of the kind is set, and then the set ones.
func sinkSenders(cfg *settings) []notify.Sender {
	out := slices.Clone(cfg.sinks.senders)

	if !slices.ContainsFunc(out, func(s notify.Sender) bool { return s.Kind() == notify.SinkWebhook }) {
		out = append(out, cfg.sinks.webhookFactory(cfg.tlsPolicy, cfg.sinks.ports))
	}

	if !slices.ContainsFunc(out, func(s notify.Sender) bool { return s.Kind() == notify.SinkChat }) {
		out = append(
			out,
			chat.NewSender(cfg.tlsPolicy,
				[]chat.Renderer{slack.New(), mattermost.New(), teams.New(), matrix.New()},
				chat.WithPorts(cfg.sinks.ports),
			),
		)
	}

	return out
}

// newSinksHandler builds the sink API, or returns nil when no sink store is
// set.
func newSinksHandler(svc services, cfg *settings, onFailure func()) (http.Handler, error) {
	if cfg.sinks.store == nil {
		return nil, nil //nolint:nilnil // No sink API: no sink store is set.
	}

	entries, ok := cfg.namespaceStore.(audit.Store)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no audit entries: %w", ErrMissingOption)
	}

	// The limits of the test route count in the database that the instances
	// share. A store that keeps no counter cannot hold them across instances,
	// so the server refuses to build the route.
	counter, ok := cfg.namespaceStore.(authgate.FailureCounter)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no shared count for the limits of tests: %w", ErrMissingOption)
	}

	service, err := sinks.NewService(sinks.Config{
		Counter:    counter,
		Store:      cfg.sinks.store,
		Sealer:     notify.SinkSealer{Namespaces: svc.secrets, Installation: nil},
		Namespaces: svc.namespaces,
		Senders:    sinkSenders(cfg),
		Ports:      cfg.sinks.ports,
		Now:        cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("sink service: %w", err)
	}

	subscriptionService, err := newSubscriptionService(svc, cfg)
	if err != nil {
		return nil, err
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return nil, err
	}

	// A subscription keeps the stable ID of the principal who made it, and the
	// dispatcher reads that principal by the ID, so the routes need the store
	// of principals.
	principals, ok := cfg.namespaceStore.(principal.Store)
	if !ok {
		return nil, fmt.Errorf("sink routes need a store that keeps principals: %w", ErrMissingOption)
	}

	handler, err := notificationsapi.NewHandler(notificationsapi.Config{
		AddressGate:    routeAddressGate(cfg),
		Sinks:          service,
		Subscriptions:  subscriptionService,
		Principals:     principals,
		Authenticator:  cfg.authenticator,
		Authorizer:     cfg.authorizer,
		Audit:          entries,
		Namespaces:     svc.namespaces,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
		Sessions:       cfg.sessionCookies,
		Idempotency:    idem,
		Logger:         cfg.logger,
		Now:            cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("sink api: %w", err)
	}

	return handler, nil
}

// newSubscriptionService builds the subscription service from the store of
// notifications. A store that keeps only sinks cannot serve the subscription
// routes, so the server refuses to build them.
func newSubscriptionService(svc services, cfg *settings) (*subscriptionsvc.Service, error) {
	subscriptions, ok := cfg.sinks.store.(notify.Subscriptions)
	if !ok {
		return nil, fmt.Errorf("sink store keeps no subscriptions: %w", ErrMissingOption)
	}

	deliveries, ok := cfg.sinks.store.(notify.Deliveries)
	if !ok {
		return nil, fmt.Errorf("sink store keeps no deliveries: %w", ErrMissingOption)
	}

	if err := resolveFilterObjects(cfg); err != nil {
		return nil, err
	}

	service, err := subscriptionsvc.NewService(subscriptionsvc.Config{
		Subscriptions: subscriptions, Deliveries: deliveries, Namespaces: svc.namespaces, Objects: cfg.sinks.objects,
		Authorizer: cfg.authorizer, Now: cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("subscription service: %w", err)
	}

	return service, nil
}
