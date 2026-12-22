package durabletest

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/durable"
)

// StuckStore is a store whose claims show an operation at
// durable.StuckStepLimit when Stuck reports true for it. A test of a domain
// uses it to run the end of a stuck step without the wait for each expiry.
type StuckStore struct {
	durable.Store

	// Canceler is the same store as a durable.StepCanceler, or nil.
	Canceler durable.StepCanceler
	Stuck    func(op durable.Operation) bool
}

// Claim implements durable.Store.
func (s StuckStore) Claim(ctx context.Context, req durable.ClaimRequest) (durable.Operation, error) {
	op, err := s.Store.Claim(ctx, req)
	if err != nil {
		return op, fmt.Errorf("claim: %w", err)
	}

	if s.Stuck(op) {
		op.LivingExpiries = durable.StuckStepLimit
	}

	return op, nil
}

// CancelBefore implements durable.StepCanceler.
func (s StuckStore) CancelBefore(ctx context.Context, id durable.ID, step string) error {
	if s.Canceler == nil {
		return fmt.Errorf("cancel operation %s: %w", id, durable.ErrInvalid)
	}

	if err := s.Canceler.CancelBefore(ctx, id, step); err != nil {
		return fmt.Errorf("cancel operation %s: %w", id, err)
	}

	return nil
}
