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
