package job

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	errDeliveryProof   = errors.New("the delivery receipt is not valid")
	errDeliveryLost    = errors.New("the delivery claim is no longer current")
	errDeliveryExpired = errors.New("the delivery expired")
)

// A delivery stop has no action or job to report, even when the check
// fails after planning. Only the fixed error can leave the service.
type deliveryStopError struct{ cause error }

func (e *deliveryStopError) Error() string { return e.cause.Error() }

func (s *service) checkDeliveryFence(ctx context.Context, f *followsAdmission, fence namespace.Fence) error {
	if f == nil {
		return nil
	}
	if fence != f.Fence {
		return &deliveryStopError{cause: namespace.ErrFenced}
	}
	return s.checkDelivery(ctx, f)
}

func (s *service) checkDelivery(ctx context.Context, f *followsAdmission) error {
	if f == nil {
		return nil
	}
	if f.Limiter == nil {
		return &deliveryStopError{cause: followsOutage(ErrCheckUnavailable)}
	}
	if f.Fence.Namespace != f.Expected.Unit.Namespace() || f.CheckDelivery == nil {
		return s.refuseProof(ctx, f)
	}
	return s.deliveryResult(ctx, f, f.CheckDelivery(ctx, f.Fence, f.Expected))
}

// A failed read can also wrap a refusal. Keep the outage first so
// that the service does not record an unproved denial.
func (s *service) deliveryResult(ctx context.Context, f *followsAdmission, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrCheckUnavailable):
		return &deliveryStopError{cause: followsOutage(ErrCheckUnavailable)}
	case errors.Is(err, errDeliveryProof):
		return s.refuseProof(ctx, f)
	case errors.Is(err, namespace.ErrFenced):
		return &deliveryStopError{cause: namespace.ErrFenced}
	case errors.Is(err, errDeliveryLost):
		return &deliveryStopError{cause: errDeliveryLost}
	case errors.Is(err, errDeliveryExpired):
		return &deliveryStopError{cause: errDeliveryExpired}
	case errors.Is(err, context.Canceled):
		return &deliveryStopError{cause: context.Canceled}
	default:
		return &deliveryStopError{cause: followsOutage(ErrCheckUnavailable)}
	}
}

func (s *service) refuseProof(ctx context.Context, f *followsAdmission) error {
	const reason = "trigger.delivery-proof"
	ns := f.Fence.Namespace
	key := denylimit.Key{Principal: "system", Action: reason, Kind: "trigger", Scope: ns}
	d := f.Limiter.Allow(key)
	// The shared recorder owns counts for other scopes.
	f.Limiter.Hold(d.Flush)
	if d.Write {
		var a Actor
		a.Principal.Subject = key.Principal
		e := s.refusedEntry(a, new(StartRequest), ActionUnitRunPlan, identity.NamespaceObject(ns))
		text := reason
		if d.Suppressed > 0 {
			text = fmt.Sprintf("%s (%d suppressed)", reason, d.Suppressed)
		}
		if err := s.recordRefusal(ctx, f.Fence, e, text); err != nil {
			f.Limiter.Release(key, d)
		}
	}
	return &deliveryStopError{cause: errDeliveryProof}
}
