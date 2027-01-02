package job

import (
	"context"
	"errors"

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
	if f.LimitProofDenial == nil {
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
	ns := f.Fence.Namespace
	f.LimitProofDenial(ns, func(reason string) error {
		var a Actor
		a.Principal.Subject = "system"
		e := s.refusedEntry(a, new(StartRequest), ActionUnitRunPlan, identity.NamespaceObject(ns))
		return s.recordRefusal(ctx, f.Fence, e, reason)
	})
	return &deliveryStopError{cause: errDeliveryProof}
}
