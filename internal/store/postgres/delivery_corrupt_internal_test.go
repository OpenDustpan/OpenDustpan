package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func TestFollowsDeliveryCorrupt(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	terminalFixture(t, s, refuseCorruptDelivery).CheckCorruption(t)
}

type terminalWrite func(context.Context, auditlock.Tx, namespace.Fence, db.FollowsDelivery, int64) error

func terminalFixture(t *testing.T, s *Store, end terminalWrite) storetest.DeliveryTerminal {
	t.Helper()
	ctx := t.Context()
	fixture := dueFixture(t, s)
	return storetest.DeliveryTerminal{
		DeliveryDue: fixture, Audit: s,
		Count: func(sql string, args ...any) int {
			t.Helper()
			var n int
			if err := s.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
		End: func(lock, fence namespace.Fence, old *storetest.DueRow, now int64) error {
			return s.inFencedUpdateTx(ctx, lock, func(locked auditlock.Tx) error {
				if old != nil {
					return end(ctx, locked, fence, db.FollowsDelivery(*old), now)
				}
				ns, err := locked.Queries().GetNamespaceID(ctx, fence.Namespace.String())
				if err != nil {
					return err
				}
				row, err := locked.Queries().
					LockDueFollowsDelivery(ctx, db.LockDueFollowsDeliveryParams{NamespaceID: ns, NowMs: now})
				if err != nil {
					return err
				}
				return end(ctx, locked, fence, row, now)
			})
		},
		FailUpdate: func() func() {
			fixture.Seed("ALTER TABLE follows_deliveries ADD CONSTRAINT canary CHECK (outcome = 'pending') NOT VALID")
			return func() { fixture.Seed("ALTER TABLE follows_deliveries DROP CONSTRAINT canary") }
		},
		FailAudit: func() func() {
			fixture.Seed("ALTER TABLE audit_entries ADD CONSTRAINT canary CHECK (false) NOT VALID")
			return func() { fixture.Seed("ALTER TABLE audit_entries DROP CONSTRAINT canary") }
		},
	}
}

func TestFollowsDeliveryDueExpiry(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	terminalFixture(t, s, expireDueFixture).CheckDueExpiry(t)
}

func TestFollowsDeliveryBadHistory(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	terminalFixture(t, s, endDueFixture).CheckBadHistory(t)
}

// endDueFixture runs the checks of a selected row in the order that a claim
// needs. It never writes a claim.
func endDueFixture(
	ctx context.Context,
	locked auditlock.Tx,
	fence namespace.Fence,
	row db.FollowsDelivery,
	now int64,
) error {
	if ended, err := refuseBadHistory(ctx, locked, fence, row, now); ended || err != nil {
		return err
	}
	id := trigger.ID(row.TriggerID)
	_, err := id.ClaimDelivery(namespace.ID(row.NamespaceID), trigger.DeliveryClaimRow{
		NamespaceID: namespace.ID(row.NamespaceID), TriggerID: id, VersionID: row.VersionID,
		SourceUnitID: row.SourceUnitID, TargetUnitID: row.TargetUnitID, RunAsID: row.RunAsID,
		Outcome: row.Outcome, PublishedAtMS: row.PublishedAtMs, NextAttemptMS: row.NextAttemptMs,
		AttemptCount: row.AttemptCount, ClaimID: row.ClaimID,
	}, "claim-new", now)
	if !errors.Is(err, trigger.ErrDeliveryExpired) {
		return err
	}
	return expireDueFixture(ctx, locked, fence, row, now)
}

// expireDueFixture tests the statement and fallback audit in the same
// transaction. Production Claim must validate the candidate before deciding
// to expire it and resolve the actor and configurer under the lock.
func expireDueFixture(
	ctx context.Context,
	locked auditlock.Tx,
	fence namespace.Fence,
	row db.FollowsDelivery,
	now int64,
) error {
	if row.Outcome != "pending" {
		return trigger.ErrNotFound
	}
	reason, err := locked.Queries().ExpireDueFollowsDelivery(ctx, db.ExpireDueFollowsDeliveryParams{
		Namespace: fence.Namespace.String(), FenceVersion: fence.FailoverVersion, NowMs: now,
		NamespaceID: row.NamespaceID, TriggerID: row.TriggerID, VersionID: row.VersionID,
		SourceUnitID: row.SourceUnitID, TargetUnitID: row.TargetUnitID, RunAsID: row.RunAsID,
		PublishedAtMs: row.PublishedAtMs, AttemptCount: row.AttemptCount, ClaimID: row.ClaimID,
		NextAttemptMs: row.NextAttemptMs, Reason: row.Reason, LimitName: row.LimitName, LimitValue: row.LimitValue,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return trigger.ErrNotFound
	}
	if err != nil {
		return namespace.ErrUnavailable
	}
	entry := storetest.UnresolvedExpiry(fence.Namespace, now, reason)
	if _, err = appendAuditEntry(ctx, locked, entry); err != nil {
		return namespace.ErrUnavailable
	}
	return nil
}
