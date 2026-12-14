package notifydispatch

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// run is one attempt of one claimed delivery.
type run struct {
	d     *Dispatcher
	fence namespace.Fence
	scope notify.Scope
	dlv   notify.Delivery
	now   time.Time
}

// result returns the attempt that records state for the live claim of r.
func (r *run) result(state notify.DeliveryState) notify.Attempt {
	return notify.Attempt{
		ID: r.dlv.ID, Owner: r.dlv.Owner, Version: r.dlv.Version, Now: r.now,
		State: state, Attempts: r.dlv.Attempts + 1, NextAt: time.Time{}, LastError: "",
		DeliveredAt: time.Time{},
	}
}

// delivered records a delivered attempt.
func (r *run) delivered(ctx context.Context) {
	a := r.result(notify.DeliveryDone)
	a.DeliveredAt = r.now
	r.store(ctx, a)
}

// skipped records a skipped attempt.
func (r *run) skipped(ctx context.Context) {
	a := r.result(notify.DeliverySkipped)
	a.DeliveredAt = r.now
	r.store(ctx, a)
}

// pending records a temporary failure with the time of the next attempt.
func (r *run) pending(ctx context.Context, next time.Time, cause error) {
	a := r.result(notify.DeliveryPending)
	a.NextAt = next
	a.LastError = notify.Class(cause)
	r.store(ctx, a)
}

// abandoned records an abandoned attempt with its class and returns the class.
func (r *run) abandoned(ctx context.Context, class string) string {
	if class == "" {
		class = notify.ClassPermanent
	}
	a := r.result(notify.DeliveryAbandoned)
	a.LastError = class
	a.DeliveredAt = r.now
	r.store(ctx, a)

	return class
}

// temporary records a failure that the port could not decide as a temporary
// failure with the wait of RetryAt, and returns its class.
func (r *run) temporary(ctx context.Context, err error) string {
	cause := fmt.Errorf("%w: %w", notify.ErrTemporary, err)
	next, ok := notify.RetryAt(r.dlv.Attempts+1, r.now, cause)
	if !ok {
		return r.abandoned(ctx, notify.ClassTemporary)
	}
	r.pending(ctx, next, cause)

	return notify.ClassTemporary
}

func (r *run) store(ctx context.Context, a notify.Attempt) {
	if err := r.d.record(ctx, r.fence, a); err != nil {
		r.d.warn(ctx, "record delivery", a.ID, err)
	}
}

// record stores the result for the live claim only. A lapsed claim gets
// ErrConflict, and the caller logs it; the next claimer sends again. The notification ID is the
// idempotency key of both senders, so the receiver can drop the duplicate.
func (d *Dispatcher) record(ctx context.Context, fence namespace.Fence, a notify.Attempt) error {
	// After a cancel, a finished send is recorded with a fresh context.
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), RecordTimeout)
		defer cancel()
	}
	if err := d.cfg.Deliveries.Record(ctx, fence, a); err != nil {
		return fmt.Errorf("record %s: %w", a.ID, err)
	}

	return nil
}
