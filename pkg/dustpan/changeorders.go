package dustpan

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	changeorderapi "opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/durable"
)

// WithChangeOrderStore sets the store of change orders. With it, the
// inventory reader and a namespace store that keeps principals, the server
// serves the change order routes under
// /api/dustpan/v1/namespaces/{namespace}/change-orders and expires idle change
// orders each hour. Without it, the server serves no change order route.
func WithChangeOrderStore(st changeorder.Store) Option {
	return func(o *settings) { o.changeOrderStore = st }
}

// The durable kind of the schedule that expires idle change orders.
const kindChangeOrderReconcile durable.Kind = changeordersvc.ReconcileName

// newChangeOrderService builds the change order service, or returns nil when
// no change order store or no inventory reader is set. owner is the instance
// that owns the durable claims of the server: the subject of the audit
// entries of an expiry.
func newChangeOrderService(cfg *settings, svc services, owner string) (changeOrderParts, error) {
	none := changeOrderParts{service: nil}
	if cfg.changeOrderStore == nil || cfg.inventoryReader == nil {
		return none, nil
	}

	people, ok := cfg.namespaceStore.(changeordersvc.People)
	if !ok {
		return none, fmt.Errorf("namespace store keeps no principals, so it cannot own change orders: %w",
			ErrMissingOption)
	}

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return none, err
	}

	recorder, err := changeorderapi.NewRecorder(cfg.authorizer, entries, svc.namespaces, cfg.logger, nil)
	if err != nil {
		return none, fmt.Errorf("change order denials: %w", err)
	}

	service, err := changeordersvc.NewService(changeordersvc.Config{
		Store: cfg.changeOrderStore, Namespaces: svc.namespaces, Units: cfg.inventoryReader, People: people,
		Authorizer: cfg.authorizer, Denials: changeorderapi.Denials{Recorder: recorder.WithLimiter(cfg.denialLimiter)},
		Instance: owner, Now: cfg.now, Logger: cfg.logger,
	})
	if err != nil {
		return none, fmt.Errorf("change order service: %w", err)
	}

	return changeOrderParts{service: service}, nil
}

// changeOrderParts holds the change order service, or a nil service when the
// server serves no change order.
type changeOrderParts struct {
	service *changeordersvc.Service
}

// newChangeOrderHandler builds the change order API. The handler is nil when
// the server has no change order service.
func newChangeOrderHandler(svc services, cfg *settings, onFailure func()) (changeOrderAPI, error) {
	none := changeOrderAPI{handler: nil}
	if svc.changeOrders == nil || cfg.changeOrderStore == nil {
		return none, nil
	}

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return none, err
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return none, err
	}

	handler, err := changeorderapi.NewHandler(changeorderapi.Config{
		Namespaces: svc.namespaces, Units: cfg.inventoryReader, Orders: cfg.changeOrderStore,
		Service: svc.changeOrders, Idempotency: idem, Authenticator: cfg.authenticator, Authorizer: cfg.authorizer,
		Audit: entries, OnAuditFailure: onFailure, DenialLimiter: cfg.denialLimiter, Sessions: cfg.sessionCookies,
		Logger: cfg.logger,
	})
	if err != nil {
		return none, fmt.Errorf("change order api: %w", err)
	}

	return changeOrderAPI{handler: handler}, nil
}

// changeOrderAPI holds the change order API, or a nil handler when the server
// serves no change order route.
type changeOrderAPI struct {
	handler http.Handler
}

// changeOrderSchedule returns the hourly schedule that expires idle change
// orders, or none when the server has no change order service.
func (s *Server) changeOrderSchedule() []durable.ScheduleSpec {
	if s.changeOrders == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: changeordersvc.ReconcileName, Kind: kindChangeOrderReconcile,
		Version: changeordersvc.ReconcileVersion, Interval: changeordersvc.ReconcileInterval, Input: nil,
	}}
}

// changeOrderReconcileKinds returns the runner kind of the schedule that
// expires idle change orders, or none when the server has no change order
// service. Its step returns the error of a run, so the runner counts a failed
// run as a failed attempt. A change order that one run could not change is
// not an error of the run: it is in the log and in the result. The output of
// the step is the result of the run in JSON.
func (s *Server) changeOrderReconcileKinds() []durable.KindSpec {
	if s.changeOrders == nil {
		return nil
	}

	return []durable.KindSpec{{
		Kind:       kindChangeOrderReconcile,
		Version:    changeordersvc.ReconcileVersion,
		MinVersion: changeordersvc.ReconcileVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: s.reconcileChangeOrders},
		},
	}}
}

// reconcileChangeOrders runs one expiry of idle change orders.
func (s *Server) reconcileChangeOrders(ctx context.Context, _ durable.StepContext) ([]byte, error) {
	res, err := s.changeOrders.ExpireIdle(ctx, s.now().UTC())
	if err != nil {
		return nil, fmt.Errorf("change order reconcile: %w", err)
	}

	s.logger.InfoContext(ctx, "change order reconcile: expired the idle change orders",
		slog.Int("expired", res.Expired), slog.Int("kept", res.Kept), slog.Int("failed", res.Failed))

	out, err := json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("change order reconcile: encode the result: %w", err)
	}

	return out, nil
}
