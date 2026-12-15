package dustpan

import (
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// WithWebhookFactoryForTest supplies a local receiver for the built-in
// sender slot without changing the address rules of a production server.
func WithWebhookFactoryForTest(build func(tlspolicy.Policy) notify.Sender) Option {
	return func(cfg *settings) {
		cfg.sinks.webhookFactory = func(p tlspolicy.Policy, _ egress.Ports) notify.Sender { return build(p) }
	}
}
