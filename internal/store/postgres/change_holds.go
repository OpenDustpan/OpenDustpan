package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// InsertHold implements jobstore.HoldTx.
func (t *jobTx) InsertHold(ctx context.Context, ns namespace.Name, tool string, h *changehold.Hold) error {
	// Defense in depth: jobstore builds the hold from a checked job. This check
	// relies on nothing before it, so no caller stores a hold that a later read
	// refuses.
	if err := h.Validate(); err != nil {
		return err
	}

	err := t.q.InsertChangeHold(ctx, db.InsertChangeHoldParams{
		UnitID: h.UnitID, Cause: string(h.Cause), JobID: h.Job, Phase: int64(h.Phase), Namespace: ns.String(),
		Tool: tool, OperationID: h.Operation, ClaimToken: h.Token, StartedAtMs: codec.Millis(h.StartedAt),
	})
	if err != nil {
		return fmt.Errorf("insert change hold: %w", err)
	}

	return nil
}

// ConfirmHold implements jobstore.HoldTx.
func (t *jobTx) ConfirmHold(ctx context.Context, key changehold.Key, token int64, at time.Time) (bool, error) {
	n, err := t.q.ConfirmChangeHold(ctx, db.ConfirmChangeHoldParams{
		EndedAtMs: pgtype.Int8{Int64: codec.Millis(at), Valid: true}, UnitID: key.UnitID,
		Cause: string(key.Cause), JobID: key.Job, Phase: int64(key.Phase), ClaimToken: token,
	})
	if err != nil {
		return false, fmt.Errorf("confirm change hold: %w", err)
	}

	return n == 1, nil
}

// OpenHold implements jobstore.HoldTx.
func (t *jobTx) OpenHold(
	ctx context.Context, key changehold.Key, code changehold.OpenCode, at time.Time,
) (bool, error) {
	n, err := t.q.OpenChangeHold(ctx, db.OpenChangeHoldParams{
		OpenedAtMs: pgtype.Int8{Int64: codec.Millis(at), Valid: true}, OpenCode: string(code),
		UnitID: key.UnitID, Cause: string(key.Cause), JobID: key.Job, Phase: int64(key.Phase),
	})
	if err != nil {
		return false, fmt.Errorf("open change hold: %w", err)
	}

	return n == 1, nil
}
