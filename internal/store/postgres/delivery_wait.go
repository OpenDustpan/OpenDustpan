package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

var _ triggerstore.DeliveryStore = triggers{s: nil}

// Wait consumes a failed claim and records the next try.
func (t triggers) Wait(
	ctx context.Context,
	d triggerstore.DeliveryTry,
	reason triggerstore.WaitReason,
	fence namespace.Fence,
) error {
	if !t.s.validDeliveryProof(d.Proof, d.Claim) {
		return triggerstore.ErrDeliveryProof
	}
	if !reason.Valid() {
		return trigger.ErrInvalid
	}
	return t.s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return t.waitInTx(ctx, q, d, reason, fence)
	})
}

func (t triggers) waitInTx(ctx context.Context, q *db.Queries, d triggerstore.DeliveryTry,
	reason triggerstore.WaitReason, fence namespace.Fence,
) error {
	ns, err := q.GetNamespaceID(ctx, fence.Namespace.String())
	if err != nil {
		return namespace.ErrUnavailable
	}
	row := d.Claim.Row()
	if namespace.ID(ns) != row.NamespaceID {
		return trigger.ErrDeliveryLost
	}
	current, err := q.SelectFollowsDeliveryForUpdate(
		ctx,
		db.SelectFollowsDeliveryForUpdateParams{
			NamespaceID: ns,
			TriggerID:   string(row.TriggerID),
			VersionID:   row.VersionID,
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return trigger.ErrDeliveryLost
	}
	if err != nil {
		return namespace.ErrUnavailable
	}
	// Sample the clock after both locks. A wait for either can cost the lease.
	now, err := storeNow(ctx, q)
	if err != nil {
		return namespace.ErrUnavailable
	}
	locked := deliveryClaimRow(current)
	// Defense in depth: repeat the proof check against the locked row.
	// The check before the transaction only excludes invalid callers.
	if proofErr := t.s.checkDeliveryReceipt(d.Proof, d.Claim, namespace.ID(ns), locked, now); proofErr != nil {
		return proofErr
	}
	next, err := d.Claim.RetryAtMS(namespace.ID(ns), locked, now)
	if err != nil {
		return err
	}
	n, err := q.WaitFollowsDelivery(ctx, db.WaitFollowsDeliveryParams{
		Namespace:        fence.Namespace.String(),
		FenceVersion:     fence.FailoverVersion,
		NowMs:            now,
		NextAttemptMs:    next,
		Reason:           reason.Code,
		LimitName:        reason.LimitName,
		LimitValue:       reason.LimitValue,
		NamespaceID:      ns,
		TriggerID:        string(row.TriggerID),
		VersionID:        row.VersionID,
		SourceUnitID:     row.SourceUnitID,
		TargetUnitID:     row.TargetUnitID,
		RunAsID:          row.RunAsID,
		PublishedAtMs:    row.PublishedAtMS,
		AttemptCount:     row.AttemptCount,
		ClaimID:          row.ClaimID,
		OldNextAttemptMs: row.NextAttemptMS,
	})
	if err != nil {
		return namespace.ErrUnavailable
	}
	if n != 1 {
		return trigger.ErrDeliveryLost
	}
	return nil
}

func deliveryClaimRow(current db.FollowsDelivery) trigger.DeliveryClaimRow {
	return trigger.DeliveryClaimRow{
		NamespaceID:   namespace.ID(current.NamespaceID),
		TriggerID:     trigger.ID(current.TriggerID),
		VersionID:     current.VersionID,
		SourceUnitID:  current.SourceUnitID,
		TargetUnitID:  current.TargetUnitID,
		RunAsID:       current.RunAsID,
		Outcome:       current.Outcome,
		PublishedAtMS: current.PublishedAtMs,
		NextAttemptMS: current.NextAttemptMs,
		AttemptCount:  current.AttemptCount,
		ClaimID:       current.ClaimID,
	}
}
