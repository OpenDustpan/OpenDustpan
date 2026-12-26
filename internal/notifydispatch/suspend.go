package notifydispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// suspendCreator suspends a subscription whose creator can no longer read the
// scope or manage its notifications. reason is the answer of
// notify.Reader.ScopeRefusal. The subscription and the notice both show it.
func (d *Dispatcher) suspendCreator(
	ctx context.Context, fence namespace.Fence, sub notify.Subscription, reason string, now time.Time,
) {
	e := d.auditEntry(sub.Scope, now)

	code := "creator-access"
	if reason == notify.ReasonCreatorAddress {
		code = "ip-allowlist"
	}

	notice := notify.SubscriptionFailingNotice(sub, sub.Version+1, e)
	notice.Summary = "Subscription " + sub.ID + " is suspended: " + reason + ". Resume it to send again."
	notice.Attributes = map[string]string{"subscription": sub.ID, "sink": sub.Sink, "reason": code}
	if err := d.cfg.Outbox.Append(ctx, fence, []notify.Notification{notice.Fit()}); err != nil {
		d.warn(ctx, "append suspend notice", sub.ID, err)
	}

	if err := d.suspend(ctx, fence, sub, reason, e); err != nil {
		d.warn(ctx, "suspend subscription", sub.ID, err)
	}
}

// suspend writes sub as suspended with reason. A conflict means that another
// instance changed the subscription first, so it is not an error.
func (d *Dispatcher) suspend(
	ctx context.Context, fence namespace.Fence, sub notify.Subscription, reason string, e audit.Entry,
) error {
	sub.State = notify.SubscriptionStateSuspended
	sub.Reason = reason
	err := d.cfg.Subscriptions.PutSubscription(ctx, sub, fence, e)
	if err != nil && !errors.Is(err, notify.ErrConflict) {
		return fmt.Errorf("suspend subscription %s: %w", sub.ID, err)
	}

	return nil
}

// suspendFailing suspends a subscription that failed for SuspendAfter.
func (d *Dispatcher) suspendFailing(
	ctx context.Context, fence namespace.Fence, scope notify.Scope, subID, class string,
) error {
	sub, ok, err := d.activeSubscription(ctx, scope, subID)
	if err != nil || !ok {
		return err
	}

	now := d.cfg.Now().UTC()
	oldest, hasDelivered, err := d.failingRun(ctx, scope, subID)
	if err != nil {
		return err
	}
	if hasDelivered || oldest.IsZero() || oldest.After(now.Add(-notify.SuspendAfter)) {
		return nil
	}

	e := d.auditEntry(scope, now)
	notice := notify.SubscriptionFailingNotice(sub, sub.Version+1, e)
	if err := d.cfg.Outbox.Append(ctx, fence, []notify.Notification{notice.Fit()}); err != nil {
		return fmt.Errorf("append suspend notice: %w", err)
	}

	return d.suspend(ctx, fence, sub, "failed for 24 hours, last error class: "+class, e)
}

// activeSubscription returns the stored subscription subID when it is active.
func (d *Dispatcher) activeSubscription(
	ctx context.Context, scope notify.Scope, subID string,
) (notify.Subscription, bool, error) {
	var none notify.Subscription
	subs, err := d.cfg.Subscriptions.Subscriptions(ctx, scope)
	if err != nil {
		return none, false, fmt.Errorf("read subscriptions: %w", err)
	}

	for i := range subs {
		if subs[i].ID == subID {
			return subs[i], subs[i].State == notify.SubscriptionStateActive, nil
		}
	}

	return none, false, nil
}

// failingRun reads the history newest first and returns the oldest creation
// time of the failing run and whether a delivered row stops it.
func (d *Dispatcher) failingRun(
	ctx context.Context, scope notify.Scope, subID string,
) (time.Time, bool, error) {
	var (
		after  *notify.DeliveryCursor
		oldest time.Time
	)

	for seen := 0; seen < HistoryScan; {
		page, err := d.cfg.Deliveries.History(ctx, scope, subID, after, HistoryPage)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("read history: %w", err)
		}

		for i := range page {
			if page[i].State == notify.DeliveryDone {
				return oldest, true, nil
			}
			oldest = oldestFailure(oldest, &page[i])
		}

		if len(page) < HistoryPage {
			break
		}

		seen += len(page)
		last := &page[len(page)-1]
		after = &notify.DeliveryCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}

	return oldest, false, nil
}

// oldestFailure returns the earlier one of oldest and the creation time of d. A
// skipped delivery is no failure of the destination, so it does not count.
func oldestFailure(oldest time.Time, d *notify.Delivery) time.Time {
	if d.State == notify.DeliverySkipped || (!oldest.IsZero() && !d.CreatedAt.Before(oldest)) {
		return oldest
	}

	return d.CreatedAt
}
