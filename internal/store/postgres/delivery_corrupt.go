package postgres

import (
	"context"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// refuseCorruptDelivery ends a row that Claim has already locked and
// classified as corrupt. locked is that same fenced transaction. It took the
// namespace audit lock before it locked the row. Any error must roll back the
// transaction.
func refuseCorruptDelivery(
	ctx context.Context,
	locked auditlock.Tx,
	fence namespace.Fence,
	row db.FollowsDelivery,
	nowMS int64,
) error {
	// Defense in depth: also refuse a stale nonpending snapshot
	// if the stored row has since returned to pending.
	if row.Outcome != "pending" {
		return trigger.ErrNotFound
	}
	entry := triggerstore.CorruptDeliveryEntry(fence.Namespace, nowMS)
	// Defense in depth: the entry takes its namespace from the fence, and the
	// update compares the fence. This check does not rely on either.
	if err := checkFencedEntry(fence, entry); err != nil {
		return namespace.ErrUnavailable
	}
	// Defense in depth: the append checks the lock too. This check comes before
	// the write, so a caller with no lock or with the lock of another namespace
	// changes no row, also when it does not roll back.
	if err := locked.Check(entry.Namespace); err != nil {
		return namespace.ErrUnavailable
	}
	n, err := locked.Queries().RefuseCorruptDelivery(ctx, db.RefuseCorruptDeliveryParams{
		Namespace: fence.Namespace.String(), FenceVersion: fence.FailoverVersion, NowMs: nowMS,
		NamespaceID: row.NamespaceID, TriggerID: row.TriggerID, VersionID: row.VersionID,
		SourceUnitID: row.SourceUnitID, TargetUnitID: row.TargetUnitID, RunAsID: row.RunAsID,
		PublishedAtMs: row.PublishedAtMs, AttemptCount: row.AttemptCount, ClaimID: row.ClaimID,
		NextAttemptMs: row.NextAttemptMs,
	})
	if err != nil {
		return namespace.ErrUnavailable
	}
	if n != 1 {
		return trigger.ErrNotFound
	}
	if _, err = appendAuditEntry(ctx, locked, entry); err != nil {
		return namespace.ErrUnavailable
	}
	return nil
}

// refuseBadHistory ends a locked row with a damaged history and reports
// whether it did. ClaimDelivery does not see these columns, and the expiry
// statement skips such a row. An aged row would then stay the oldest one and
// stop the other deliveries of its namespace. So call this before
// ClaimDelivery, in the same transaction and under the namespace audit lock.
// The caller must roll back on each error, because the row can then be ended
// with no audit entry.
func refuseBadHistory(
	ctx context.Context,
	locked auditlock.Tx,
	fence namespace.Fence,
	row db.FollowsDelivery,
	nowMS int64,
) (bool, error) {
	history := triggerstore.DeliveryHistory{
		Reason: row.Reason, LimitName: row.LimitName, LimitValue: row.LimitValue,
		StartedBy: row.StartedBy, EndedAtMS: row.EndedAtMs,
	}
	if history.Valid() {
		return false, nil
	}
	if err := refuseCorruptDelivery(ctx, locked, fence, row, nowMS); err != nil {
		return false, err
	}
	return true, nil
}
