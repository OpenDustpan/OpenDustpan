package notifydispatch

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/notify/post"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/sinks"
)

// failures keeps the class of the last failure of each subscription in one
// deliver round. Sink groups send at once, so it has a lock.
type failures struct {
	mu    sync.Mutex
	bySub map[string]string
}

func (f *failures) add(sub, class string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bySub[sub] = class
}

// deliverRound claims the due deliveries and sends them.
func (d *Dispatcher) deliverRound(ctx context.Context) error {
	scopes, err := d.cfg.Deliveries.DueScopes(ctx, d.cfg.Now().UTC())
	if err != nil {
		return unlessStopped(ctx, fmt.Errorf("list due scopes: %w", err))
	}

	return eachScope(ctx, scopes, d.deliverScope)
}

func (d *Dispatcher) deliverScope(ctx context.Context, scope notify.Scope) error {
	fence, err := d.cfg.Fencer.Fence(ctx, scope)
	if err != nil {
		return fmt.Errorf("read the fence: %w", err)
	}

	owner := ident.NewID("owner-")
	failed := &failures{mu: sync.Mutex{}, bySub: map[string]string{}}

	// A full batch starts the next claim at once.
	for {
		claimed, err := d.cfg.Deliveries.Claim(ctx, fence, notify.ClaimRequest{
			Scope: scope, Owner: owner, Now: d.cfg.Now().UTC(), Lease: ClaimLease, Limit: ClaimLimit,
		})
		if err != nil {
			return fmt.Errorf("claim deliveries: %w", err)
		}

		d.sendGroups(ctx, fence, scope, claimed, failed)

		if len(claimed) < ClaimLimit {
			break
		}
	}

	// Suspend after 24 hours for each subscription that failed in this round.
	for subID, class := range failed.bySub {
		if err := d.suspendFailing(ctx, fence, scope, subID, class); err != nil {
			return err
		}
	}

	return nil
}

// sendGroups sends the claimed deliveries grouped by sink. A group sends in
// order, and the groups send at once.
func (d *Dispatcher) sendGroups(
	ctx context.Context, fence namespace.Fence, scope notify.Scope, claimed []notify.Delivery, failed *failures,
) {
	groups := map[string][]notify.Delivery{}
	var order []string
	for i := range claimed {
		sinkID := claimed[i].Sink
		if _, ok := groups[sinkID]; !ok {
			order = append(order, sinkID)
		}
		groups[sinkID] = append(groups[sinkID], claimed[i])
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, ParallelSinks)

	for _, sinkID := range order {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			d.sendGroup(ctx, fence, scope, groups[sinkID], failed)
		})
	}

	wg.Wait()
}

// sendGroup sends the deliveries of one sink. A slow sink never blocks another
// sink. The group stops before its next send when the lease is too near.
func (d *Dispatcher) sendGroup(
	ctx context.Context, fence namespace.Fence, scope notify.Scope, ds []notify.Delivery, failed *failures,
) {
	for i := range ds {
		if d.cfg.Now().UTC().Add(sinks.SendTimeout).After(ds[i].LeaseUntil) {
			return
		}

		r := &run{d: d, fence: fence, scope: scope, dlv: ds[i], now: d.cfg.Now().UTC()}
		if class := r.attempt(ctx); class != "" {
			failed.add(ds[i].Subscription, class)
		}

		if ctx.Err() != nil {
			return
		}
	}
}

// attempt does one attempt. It returns the class of a failure that counts for
// the suspend rule, or "" when the attempt did not fail.
func (r *run) attempt(ctx context.Context) string {
	sub, err := r.d.storedSubscription(ctx, r.scope, r.dlv.Subscription)
	if err != nil {
		return r.temporary(ctx, err)
	}

	n, err := r.d.cfg.Fetcher.Notification(ctx, r.scope, r.dlv.Notification)
	if err != nil {
		if errors.Is(err, notify.ErrNotFound) {
			r.skipped(ctx)

			return ""
		}

		return r.temporary(ctx, err)
	}

	// Defense in depth: do not pass a restored personal notice to the
	// subscription reader, even through the refusal path of BeforeAttempt.
	if n.Type == notify.TokenExpiryWarning {
		r.skipped(ctx)

		return ""
	}

	if class, stop := r.creatorLost(ctx, sub); stop {
		return class
	}

	if err := notify.BeforeAttempt(ctx, r.dlv, sub, n, access{Reader: r.d.cfg.Reader}); err != nil {
		return r.refused(ctx, err)
	}

	return r.send(ctx, n)
}

// creatorLost checks that the creator of sub can still manage the
// notifications of the scope. When the creator cannot, it suspends sub and
// skips the delivery. The bool is true when the attempt ends here, and the
// string is then the result of the attempt. A delivery that sub no longer sends
// gives no suspend: BeforeAttempt refuses it.
//
// Defense in depth: managedSubscriptions makes the same check before the server
// makes a delivery. This check stays, because the creator can lose the access
// while the delivery is pending.
func (r *run) creatorLost(ctx context.Context, sub notify.Subscription) (string, bool) {
	if !notify.SendsFor(sub, r.dlv) {
		return "", false
	}

	refusal, err := r.d.cfg.Reader.ScopeRefusal(ctx, sub.CreatedBy, r.scope)
	if err != nil {
		return r.temporary(ctx, err), true
	}

	if refusal == "" {
		return "", false
	}

	r.d.suspendCreator(ctx, r.fence, sub, refusal, r.now)
	r.skipped(ctx)

	return "", true
}

// refused handles a delivery that BeforeAttempt did not allow. A refusal of
// access skips this one delivery, and the subscription stays active: its
// creator can still read other notifications. The delivery records the skip.
// When the reader refused, it records the missing action in the audit log.
func (r *run) refused(ctx context.Context, err error) string {
	if !errors.Is(err, notify.ErrNoAccess) {
		return r.temporary(ctx, err)
	}

	r.skipped(ctx)

	return ""
}

// send opens the destination of the sink of the delivery and sends n.
func (r *run) send(ctx context.Context, n notify.Notification) string {
	sink, err := r.d.findSink(ctx, r.scope, r.dlv.Sink)
	if err != nil {
		if errors.Is(err, notify.ErrNotFound) {
			return r.abandoned(ctx, notify.ClassPermanent)
		}

		return r.temporary(ctx, err)
	}

	sender, ok := r.d.cfg.Senders[sink.Kind]
	if !ok {
		return r.abandoned(ctx, notify.ClassPermanent)
	}

	sealed, err := r.d.cfg.Subscriptions.SinkSecrets(ctx, r.scope, sink.ID)
	if err != nil {
		return r.temporary(ctx, err)
	}

	dest, err := r.d.cfg.Sealer.OpenDestination(ctx, sink, sealed)
	if err != nil {
		// The sink and its secrets are two reads. A change of the sink between
		// them, for example a rotation of the signing keys, says nothing about
		// the receiver, so the next attempt reads both again, and the attempt
		// does not count as a failure that suspends the subscription. A read
		// that fails decides nothing. The limit on the attempts ends the
		// retries in both cases.
		changed, readErr := r.changedSince(ctx, sink)
		if readErr != nil {
			return r.temporary(ctx, readErr)
		}

		if changed {
			r.temporary(ctx, err)

			return ""
		}

		r.abandoned(ctx, notify.ClassPermanent)
		if errors.Is(err, notify.ErrNoURL) {
			return notify.ClassPermanent
		}

		return notify.Class(err)
	}
	defer dest.Clear()

	if err := sinks.CheckAddress(sink, dest.URL, r.d.cfg.Ports); err != nil {
		// Defense in depth: the sender guards the dial too; this check stays
		// so that a refused address never reaches the sender.
		return r.abandoned(ctx, notify.ClassRefused)
	}

	// The reader needs both unit IDs. No sender, including a custom one,
	// needs the private source ID.
	// Defense in depth: the webhook and chat encoders remove it too. This
	// filter does not rely on them, so that a custom sender never gets it.
	if n.Type == post.DeliveryDelayed {
		n.Attributes = post.Attributes(n.Type, n.Attributes)
	}

	return r.deliver(ctx, sender, notify.Message{
		Notification: n, Sink: sink, Secrets: secretsOf(dest), To: dest.URL, Actions: nil,
	})
}

// changedSince reports whether the stored sink has another version than sink.
// A deleted sink reports false.
func (r *run) changedSince(ctx context.Context, sink notify.Sink) (bool, error) {
	now, err := r.d.findSink(ctx, r.scope, sink.ID)
	if errors.Is(err, notify.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return now.Version != sink.Version, nil
}

// secretsOf returns the secrets that a sender needs: the access token of a
// chat sink, else the signing keys.
func secretsOf(dest notify.Destination) [][]byte {
	if dest.AuthSecret != nil {
		return [][]byte{dest.AuthSecret}
	}

	return dest.Keys
}

// deliver sends m and records the result. A permanent or refused failure
// abandons at once; a temporary failure retries with the wait of RetryAt, and
// the 15th failed attempt abandons.
func (r *run) deliver(ctx context.Context, sender notify.Sender, m notify.Message) string {
	// Defense in depth: the webhook client has its own timeout too. This
	// deadline stays so that a sender with no timeout of its own cannot hold
	// the group of its sink until the lease ends. It does not rely on the
	// client of the sender.
	sendCtx, cancel := context.WithTimeout(ctx, sinks.SendTimeout)
	defer cancel()

	sendErr := sender.Send(sendCtx, m)
	if sendErr == nil {
		r.delivered(ctx)

		return ""
	}

	// If shutdown interrupted the send, leave the delivery for the next
	// holder of the lease. A timeout of the sender alone counts as an attempt.
	if err := ctx.Err(); err != nil && errors.Is(sendErr, err) {
		return ""
	}

	class := notify.Class(sendErr)
	if next, ok := notify.RetryAt(r.dlv.Attempts+1, r.now, sendErr); ok {
		r.pending(ctx, next, sendErr)
	} else {
		r.abandoned(ctx, class)
	}

	return class
}

// storedSubscription returns the stored subscription id, or the zero
// subscription for a delivery with no subscription or one that is gone. It
// returns an error when the read fails, so a read error never skips a delivery.
func (d *Dispatcher) storedSubscription(
	ctx context.Context, scope notify.Scope, id string,
) (notify.Subscription, error) {
	var none notify.Subscription
	if id == "" {
		return none, nil
	}

	subs, err := d.cfg.Subscriptions.Subscriptions(ctx, scope)
	if err != nil {
		return none, fmt.Errorf("read subscriptions: %w", err)
	}

	for i := range subs {
		if subs[i].ID == id {
			return subs[i], nil
		}
	}

	return none, nil
}

func (d *Dispatcher) findSink(ctx context.Context, scope notify.Scope, id string) (notify.Sink, error) {
	var none notify.Sink
	list, err := d.cfg.Subscriptions.Sinks(ctx, scope)
	if err != nil {
		return none, fmt.Errorf("read sinks: %w", err)
	}

	for i := range list {
		if list[i].ID == id {
			return list[i], nil
		}
	}

	return none, fmt.Errorf("sink %s: %w", id, notify.ErrNotFound)
}
