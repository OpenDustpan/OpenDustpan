package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var _ audit.Feed = (*Store)(nil)

// After implements audit.Feed: at most limit entries of ns above after,
// oldest first.
func (s *Store) After(ctx context.Context, ns namespace.Name, after int64, limit int) ([]audit.Entry, error) {
	rows, err := s.queries.ListAuditChainPage(ctx, db.ListAuditChainPageParams{
		Namespace: ns.String(),
		Sequence:  after,
		Limit:     int32(min(max(limit, 0), math.MaxInt32)),
	})
	if err != nil {
		return nil, fmt.Errorf("select audit entries after %d: %w", after, err)
	}

	entries := make([]audit.Entry, 0, len(rows))
	for i := range rows {
		e, err := fromAuditRow(&rows[i])
		if err != nil {
			return nil, err
		}

		entries = append(entries, e)
	}

	return entries, nil
}

// SinkCursor implements audit.Feed. A sink with no row reads 0.
func (s *Store) SinkCursor(ctx context.Context, sink string, ns namespace.Name) (int64, error) {
	seq, err := s.queries.GetAuditSinkCursor(ctx, db.GetAuditSinkCursorParams{Sink: sink, Namespace: ns.String()})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("read audit sink cursor: %w", err)
	}

	return seq, nil
}

// AuditSinkLag reads all scopes and their cursors in one snapshot per sink.
// Use the probe clock and the same age calculation as the shipper.
func (s *Store) AuditSinkLag(ctx context.Context, sink string, now time.Time) (float64, error) {
	rows, err := s.queries.ListAuditSinkPending(ctx, db.ListAuditSinkPendingParams{
		Installation: audit.ServerScope.String(), Sink: sink,
	})
	if err != nil {
		return 0, fmt.Errorf("read pending audit entries: %w", err)
	}

	var lag float64
	for _, row := range rows {
		// After refuses a malformed origin. A narrow read must refuse it too.
		_, originErr := audit.NewOrigin(audit.OriginArgs{
			Run: row.AgentRun, Session: row.AgentSession, Tool: row.Tool, ArgsDigest: row.ArgsDigest,
			BreakGlass: row.BreakGlass, DelegationID: row.DelegationID, SecretStage: row.SecretStage,
		})
		if originErr != nil {
			return 0, fmt.Errorf("read pending audit origin: %w", originErr)
		}
		lag = max(lag, audit.LagSeconds(codec.FromMillis(row.AtMs), now))
	}
	return lag, nil
}

// AdvanceSinkCursor implements audit.Feed: it moves the cursor up in one
// transaction with the fence check, and never moves it down. The write
// checks claim with the claim rule of the sink lease, and answers
// durable.ErrClaimLost when claim is not the live claim of the sink. The
// cursor of audit.ServerScope has no fence: the scope describes the
// installation.
// The advance runs on the control path with no installation state check:
// the shipper of a sink is no tool or installation API request, and a
// refused advance in maintenance mode would deliver the same entries again
// in a loop.
func (s *Store) AdvanceSinkCursor(
	ctx context.Context,
	fence namespace.Fence,
	claim durable.Claim,
	sink string,
	seq int64,
) error {
	inTx := func(fn func(q *db.Queries) error) error {
		return s.inMinimumFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error { return fn(locked.Queries()) })
	}
	if fence.Namespace == audit.ServerScope {
		inTx = func(fn func(q *db.Queries) error) error { return s.inMinimumTx(ctx, fn) }
	}

	return inTx(func(q *db.Queries) error {
		now, err := checkSinkClaim(ctx, q, sink, claim)
		if err != nil {
			return err
		}

		err = q.AdvanceAuditSinkCursor(ctx, db.AdvanceAuditSinkCursorParams{
			Sink:        sink,
			Namespace:   fence.Namespace.String(),
			Sequence:    seq,
			UpdatedAtMs: now,
		})
		if err != nil {
			return fmt.Errorf("advance audit sink cursor: %w", err)
		}

		return nil
	})
}
