package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// endOpenHold saves one prepared end. Only call it in the transaction that
// checks the whole release, protects the state and appends the audit entry.
// A mismatch must roll back that transaction, including earlier ends.
func endOpenHold(ctx context.Context, q *db.Queries, ended *changehold.Hold) error {
	if err := ended.ValidateRelease(); err != nil {
		return err
	}

	n, err := q.ReleaseChangeHold(ctx, db.ReleaseChangeHoldParams{
		UnitID: ended.UnitID, Cause: string(ended.Cause), JobID: ended.Job, Phase: int64(ended.Phase),
		OperationID: ended.Operation, ClaimToken: ended.Token, StartedAtMs: codec.Millis(ended.StartedAt),
		OpenedAtMs: pgtype.Int8{Int64: codec.Millis(ended.OpenedAt), Valid: true}, OpenCode: string(ended.OpenCode),
		EndedAtMs: pgtype.Int8{Int64: codec.Millis(ended.EndedAt), Valid: true},
		EndedBy:   ended.EndedBy, EndReason: ended.EndReason,
	})
	if err != nil {
		return fmt.Errorf("release change hold: %w", err)
	}
	if n != 1 {
		return changehold.ErrChanged
	}

	return nil
}
