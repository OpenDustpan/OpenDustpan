package postgres

import (
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// deliveryReceipt must stay private to the store that commits the claim.
// Keep the original value. The next attempt can have the same timestamp
// for two different claim times.
type deliveryReceipt struct {
	issuer *Store
	claim  trigger.ClaimedDelivery
}

// checkDeliveryReceipt checks a try against the row and clock in the
// write transaction. The caller must also check the fence and grants.
func (s *Store) checkDeliveryReceipt(proof any, snapshot trigger.ClaimedDelivery,
	ns namespace.ID, current trigger.DeliveryClaimRow, nowMS int64,
) error {
	if !s.validDeliveryProof(proof, snapshot) {
		return triggerstore.ErrDeliveryProof
	}
	return snapshot.Check(ns, current, nowMS)
}

func (s *Store) validDeliveryProof(proof any, snapshot trigger.ClaimedDelivery) bool {
	// Defense in depth: a caller can construct a valid domain claim and
	// choose its time. Only accept this store's exact type and original claim.
	r, ok := proof.(deliveryReceipt)
	return ok && s != nil && r.issuer == s && r.claim == snapshot && snapshot != (trigger.ClaimedDelivery{})
}
