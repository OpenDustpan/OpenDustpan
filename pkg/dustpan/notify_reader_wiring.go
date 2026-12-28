package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/notifydispatch"
	"opendustpan.org/opendustpan/pkg/identity"
)

// notifyReaderSurface names the refusal recorder of the notification reader in
// the key of the shared denial limiter.
const notifyReaderSurface = "notify-reader"

// notifyDenials adapts the shared denial recorder to the denialWriter of the
// notification reader. The recorder writes the entry within the bound of the
// shared denial limiter. It never returns an error: it counts a failed append
// in the audit append failure counter, and the reader still refuses.
type notifyDenials struct {
	rec *refusal.Recorder
}

// Deny implements denialWriter.
func (d notifyDenials) Deny(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, reason string,
) error {
	// Each reason is a constant of the reader. As a part of the key, it keeps a
	// missing grant and an IP allowlist from sharing one entry of the limiter.
	d.rec.RecordKeyed(ctx, nil, p, refusal.Denial{
		Action: action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reason, ByClient: false})

	return nil
}

// productionNotifyReader builds the Reader of the notification dispatcher from
// the principal store, the namespace service, the authorizer and the shared
// denial limiter of the server. It reports false, with no error, when the
// namespace store keeps no principals: the dispatcher then does not start,
// because it cannot check who may read a notification. It returns an error
// when the namespace store keeps no audit entries or when a port of the reader
// is missing.
func productionNotifyReader(
	cfg *settings, svc services, observed *metrics.ServerMetrics,
) (*notifyReader, bool, error) {
	principals, err := newPrincipalService(cfg, svc.access)
	if err != nil {
		return nil, false, err
	}

	if principals == nil {
		return nil, false, nil
	}

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, false, err
	}

	rec, err := refusal.New(nil, entries, svc.namespaces, cfg.logger, func() { observed.IncAuditAppendFailure() })
	if err != nil {
		return nil, false, fmt.Errorf("notification reader refusal recorder: %w", err)
	}

	rec = rec.WithLimiter(cfg.denialLimiter).WithSurface(notifyReaderSurface)

	reader, err := newNotifyReader(principals, svc.namespaces, cfg.authorizer, notifyDenials{rec: rec})
	if err != nil {
		return nil, false, err
	}

	reader.units = cfg.inventoryReader

	return reader, true, nil
}

// newNotifyWorker builds the notification dispatcher of the worker. It reports
// false, with no error, when the server sends no notification: it has no sink
// store, or it has no principal store for the Reader. The Reader of the server
// comes from its principal store, namespace service, authorizer and shared
// denial limiter. WithNotifyReader replaces it, for a test.
func newNotifyWorker(
	cfg *settings, svc services, observed *metrics.ServerMetrics,
) (*notifydispatch.Dispatcher, bool, error) {
	if cfg.sinks.store == nil {
		return nil, false, nil
	}

	if cfg.sinks.reader == nil {
		reader, ok, err := productionNotifyReader(cfg, svc, observed)
		if err != nil || !ok {
			return nil, false, err
		}

		cfg.sinks.reader = reader
	}

	dispatcher, err := newNotifyDispatcher(cfg, svc)
	if err != nil {
		return nil, false, err
	}

	return dispatcher, true, nil
}
