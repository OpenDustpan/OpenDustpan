package changeordersvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The schedule of the expiry of idle change orders.
const (
	// ReconcileName is the name and the kind of the schedule.
	ReconcileName = "changeorder.reconcile"
	// ReconcileVersion is the version of the schedule.
	ReconcileVersion = 1
	// ReconcileInterval is the time between two runs.
	ReconcileInterval = time.Hour
)

// maxPagesPerNamespace bounds the pages that one run reads in one
// namespace. A namespace holds at most changeorder.MaxOpenPerNamespace
// change orders that are not terminal, so the bound is never reached.
const maxPagesPerNamespace = changeorder.MaxOpenPerNamespace/changeorder.MaxPageSize + 1

// ExpireResult counts what one run did.
type ExpireResult struct {
	// Expired counts the change orders that the run ended expired.
	Expired int `json:"expired"`
	// Kept counts the change orders that saw a write in the idle timeout or
	// that are applying.
	Kept int `json:"kept"`
	// Failed counts the change orders and the namespaces that the run could
	// not read or change. The log names each one.
	Failed int `json:"failed"`
}

// openStates returns the states that are not terminal.
func openStates() []changeorder.State {
	var out []changeorder.State

	for _, st := range changeorder.States() {
		if !st.Terminal() {
			out = append(out, st)
		}
	}

	return out
}

// ExpireIdle ends expired each change order that is not terminal and saw no
// write for changeorder.DefaultIdleTimeout at now. The instance of the
// service is the actor, and each expiry writes one audit entry in the
// transaction of its write. A change order that saw a recent write is kept.
// An error of one namespace or one change order is logged, and the run goes
// on with the next one. It returns an error only when it cannot list the
// namespaces or when the agent rule refuses the actor.
func (s *Service) ExpireIdle(ctx context.Context, now time.Time) (ExpireResult, error) {
	res := ExpireResult{Expired: 0, Kept: 0, Failed: 0}

	actor := changeorder.Actor{PrincipalID: "", Subject: s.instance, Kind: identity.KindService, Agent: ""}
	if err := changeorder.CheckAgent(changeorder.MethodExpire, actor); err != nil {
		return res, err
	}

	all, err := s.namespaces.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list namespaces: %w", err)
	}

	for _, n := range all {
		if err := s.expireNamespace(ctx, n, now, &res); err != nil {
			res.Failed++

			s.logger.WarnContext(ctx, "change order expiry: the namespace failed",
				slog.String("namespace", n.Name.String()), slog.String("error", err.Error()))
		}
	}

	return res, nil
}

// expireNamespace expires the idle change orders of n, page by page.
func (s *Service) expireNamespace(ctx context.Context, n namespace.Namespace, now time.Time, res *ExpireResult) error {
	q := changeorder.Filter{
		Namespace: n.Name, States: openStates(), Unit: "", Author: "",
		PageSize: changeorder.MaxPageSize, PageToken: "",
	}

	for range maxPagesPerNamespace {
		page, err := s.store.ListChangeOrders(ctx, q)
		if err != nil {
			return fmt.Errorf("list change orders: %w", err)
		}

		for i := range page.Orders {
			s.expireOne(ctx, n, page.Orders[i], now, res)
		}

		if page.NextPageToken == "" {
			return nil
		}

		q.PageToken = page.NextPageToken
	}

	return nil
}

// expireOne expires o when it is idle. changeorder.ErrTransition means a
// recent write or the state applying, and is not an error.
func (s *Service) expireOne(
	ctx context.Context, n namespace.Namespace, o changeorder.Order, now time.Time, res *ExpireResult,
) {
	// Defense in depth: the store lists the namespace of the filter, and it
	// refuses a fence of another namespace. This check stays so that a
	// change order of another namespace is never ended with this fence.
	if o.Namespace() != n.Name {
		res.Failed++

		s.logger.WarnContext(ctx, "change order expiry: the store listed a change order of another namespace",
			slog.String("namespace", n.Name.String()), slog.String("change_order", o.ID().String()))

		return
	}

	// The domain value decides before the store runs, so a change order with
	// a recent write costs no write transaction. The store decides again on
	// the version that its transaction reads.
	if _, err := o.Expire(now); err != nil {
		if errors.Is(err, changeorder.ErrTransition) {
			res.Kept++

			return
		}

		res.Failed++

		s.logger.WarnContext(ctx, "change order expiry: the change order cannot expire",
			slog.String("namespace", n.Name.String()), slog.String("change_order", o.ID().String()),
			slog.String("error", err.Error()))

		return
	}

	entry := s.expireEntry(ctx, o, now)

	_, err := s.store.ExpireChangeOrder(ctx, o.ID(), now,
		changeorder.Fenced{Fence: n.Fence(), Entries: []audit.Entry{entry}})

	switch {
	case err == nil:
		res.Expired++
	case errors.Is(err, changeorder.ErrTransition), errors.Is(err, changeorder.ErrFinished):
		// A write between the list and the expiry: not an error.
		res.Kept++
	default:
		res.Failed++

		s.logger.WarnContext(ctx, "change order expiry failed",
			slog.String("namespace", n.Name.String()), slog.String("change_order", o.ID().String()),
			slog.String("error", err.Error()))
	}
}
