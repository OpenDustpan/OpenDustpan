package notifydispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// routeRound routes the notifications above the cursor of each scope.
func (d *Dispatcher) routeRound(ctx context.Context) error {
	scopes, err := d.cfg.Outbox.Scopes(ctx, CursorName)
	if err != nil {
		return fmt.Errorf("list outbox scopes: %w", err)
	}

	for _, scope := range scopes {
		// A scope of another installation is skipped in this round. Any other
		// error, also a fence that moved, stops the round.
		if err := d.routeScope(ctx, scope); err != nil && !skipScope(err) {
			return err
		}
	}

	return nil
}

func (d *Dispatcher) routeScope(ctx context.Context, scope notify.Scope) error {
	fence, err := d.cfg.Fencer.Fence(ctx, scope)
	if err != nil {
		return fmt.Errorf("fence %s: %w", scope, err)
	}

	cursor, err := d.cfg.Outbox.Cursor(ctx, CursorName, scope)
	if err != nil {
		return fmt.Errorf("read cursor: %w", err)
	}

	ns, err := d.cfg.Outbox.After(ctx, scope, cursor, RouteBatch)
	if err != nil {
		return fmt.Errorf("read outbox: %w", err)
	}

	if len(ns) == 0 {
		return nil
	}

	ds, last, err := d.routeNotifications(ctx, fence, scope, ns)
	if err != nil {
		return err
	}

	// Enqueue is idempotent, so a repeated round makes no second delivery.
	if len(ds) > 0 {
		if err := d.cfg.Deliveries.Enqueue(ctx, fence, ds); err != nil {
			return fmt.Errorf("enqueue deliveries: %w", err)
		}
	}

	move := notify.CursorMove{Name: CursorName, Scope: scope, From: cursor, To: last}
	if err := d.cfg.Outbox.MoveCursor(ctx, fence, move); err != nil {
		// Another instance routed it.
		if errors.Is(err, notify.ErrConflict) {
			return nil
		}

		return fmt.Errorf("move cursor: %w", err)
	}

	return nil
}

// routeNotifications routes ns and returns the deliveries to enqueue and the
// sequence of the last notification. The cursor never passes a notification
// that failed to route.
func (d *Dispatcher) routeNotifications(
	ctx context.Context, fence namespace.Fence, scope notify.Scope, ns []notify.Notification,
) ([]notify.Delivery, int64, error) {
	now := d.cfg.Now().UTC()

	subs, err := d.managedSubscriptions(ctx, fence, scope, now)
	if err != nil {
		return nil, 0, err
	}

	var (
		ds   []notify.Delivery
		last int64
	)

	for i := range ns {
		matched, err := notify.Route(
			ctx,
			ns[i],
			subs,
			routePorts{Reader: d.cfg.Reader, FilterObjects: d.cfg.Objects},
			nil,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("route %s: %w", ns[i].ID, err)
		}

		for j := range matched {
			ds = append(ds, newDelivery(scope, ns[i].ID, &matched[j], now))
		}

		last = ns[i].Sequence
	}

	return ds, last, nil
}

// managedSubscriptions returns the active subscriptions of scope whose creator can
// still manage the notifications of the scope. It suspends each other active
// one. notify.Route skips a notification that the creator cannot read and makes
// no delivery, so without this check a subscription with no pending delivery
// would stay active and send nothing.
func (d *Dispatcher) managedSubscriptions(
	ctx context.Context, fence namespace.Fence, scope notify.Scope, now time.Time,
) ([]notify.Subscription, error) {
	all, err := d.cfg.Subscriptions.Subscriptions(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("read subscriptions: %w", err)
	}

	subs := make([]notify.Subscription, 0, len(all))

	for i := range all {
		if all[i].State != notify.SubscriptionStateActive {
			continue
		}

		ok, err := notify.CreatorManages(ctx, all[i], d.cfg.Reader)
		if err != nil {
			return nil, fmt.Errorf("route: %w", err)
		}

		if !ok {
			d.suspendCreator(ctx, fence, scope, all[i], now)

			continue
		}

		subs = append(subs, all[i])
	}

	return subs, nil
}

// newDelivery returns the pending delivery of notification id to the sink of sub.
func newDelivery(scope notify.Scope, id string, sub *notify.Subscription, now time.Time) notify.Delivery {
	return notify.Delivery{
		ID: ident.NewID(notify.DeliveryIDPrefix), Notification: id, Scope: scope, Subscription: sub.ID,
		Sink: sub.Sink, Contact: "", Principal: sub.CreatedBy, State: notify.DeliveryPending,
		Attempts: 0, CreatedAt: now, Redeliveries: 0, NextAt: now, LastError: "",
		DeliveredAt: time.Time{}, Owner: "", LeaseUntil: time.Time{}, Version: 0,
	}
}

// routePorts gives notify.Route the reader and the units of the dispatcher.
type routePorts struct {
	notify.Reader
	notify.FilterObjects
}
