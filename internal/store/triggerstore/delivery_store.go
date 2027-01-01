package triggerstore

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// ErrDeliveryProof reports a missing receipt or one that does not match
// the issuer and the original claim. Only a proven try can lose its lease.
var ErrDeliveryProof = errors.New("invalid delivery receipt")

// DeliveryStore consumes a failed try once. Wait checks proof before the
// transaction and returns ErrDeliveryProof for a mismatch. A stale fence
// gives namespace.ErrFenced. A changed row or lost lease gives
// trigger.ErrDeliveryLost before trigger.ErrDeliveryExpired.
type DeliveryStore interface {
	Wait(ctx context.Context, d DeliveryTry, reason WaitReason, fence namespace.Fence) error
}

// DeliveryTry pairs a claim with the receipt of the issuing store.
type DeliveryTry struct {
	Claim trigger.ClaimedDelivery
	Proof any
}

// WaitReason records a failure and the limit for job.limit.
type WaitReason struct {
	Code, LimitName string
	LimitValue      int64
}

// Valid checks the same reason and limit that the database write requires.
func (w WaitReason) Valid() bool {
	h := DeliveryHistory{Reason: w.Code, LimitName: w.LimitName, LimitValue: w.LimitValue, StartedBy: "", EndedAtMS: 0}
	return w.Code != "" && h.Valid()
}
