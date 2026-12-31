package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var _ job.UnstoredRetention = (*Store)(nil)

const (
	maxExpiredUnstored = 1000
	recoveryResultNone = "none"
)

// ListExpiredUnstoredStates implements job.UnstoredRetention.
func (s *Store) ListExpiredUnstoredStates(
	ctx context.Context, now time.Time, limit int,
) ([]job.UnstoredExpired, error) {
	if now.IsZero() || limit < 1 || limit > maxExpiredUnstored {
		return nil, fmt.Errorf("%w: expired recovery file list", job.ErrInvalid)
	}

	var out []job.UnstoredExpired

	err := s.inTx(ctx, func(q *db.Queries) error {
		rows, err := q.ListExpiredJobUnstoredStates(ctx, db.ListExpiredJobUnstoredStatesParams{
			NowMs:    pgtype.Int8{Int64: codec.Millis(now), Valid: true},
			RowLimit: int32(limit), //nolint:gosec // limit is at most maxExpiredUnstored.
		})
		if err != nil {
			return fmt.Errorf("select expired recovery files: %w", err)
		}

		out = make([]job.UnstoredExpired, 0, len(rows))
		for i := range rows {
			r := &rows[i]
			rec, convErr := unstoredReceiptOf(db.JobUnstoredState{
				NamespaceID: r.NamespaceID, JobID: r.JobID, AttemptID: r.AttemptID, InvocationID: r.InvocationID,
				WorkspaceID: r.WorkspaceID, SessionID: r.SessionID, Step: r.Step, ClaimID: r.ClaimID,
				Timing: r.Timing, Result: r.Result, Reason: r.Reason, ItemKey: r.ItemKey, BlobKey: r.BlobKey,
				StoredMd5: r.StoredMd5, StoredSize: r.StoredSize, Sha256: r.Sha256, Size: r.Size,
				ReceivedAtMs: r.ReceivedAtMs, StoredAtMs: r.StoredAtMs, ExpiresAtMs: r.ExpiresAtMs,
				ReconciledAtMs: r.ReconciledAtMs, StoredVersionID: r.StoredVersionID, StoredBy: r.StoredBy,
			})
			if convErr != nil {
				return convErr
			}
			name, parseErr := namespace.ParseName(r.Namespace)
			if parseErr != nil {
				return fmt.Errorf("%w: expired recovery file namespace", job.ErrInvalid)
			}
			out = append(out, job.UnstoredExpired{
				Namespace: name,
				Fence:     namespace.Fence{Namespace: name, FailoverVersion: r.FailoverVersion},
				Receipt:   rec,
			})
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// PurgeExpiredUnstoredState implements job.UnstoredRetention.
//
//nolint:cyclop,gocognit // The transactional purge checks each receipt field, clock and key before deletion.
func (s *Store) PurgeExpiredUnstoredState(
	ctx context.Context, fence namespace.Fence, item job.UnstoredExpired,
) (job.UnstoredReceipt, error) {
	if item.Namespace != fence.Namespace || item.Receipt.Job == "" || item.Receipt.Attempt == "" ||
		item.Receipt.Invocation == "" {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: expired recovery file", job.ErrInvalid)
	}

	var out job.UnstoredReceipt

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		row, err := q.GetJobUnstoredState(ctx, db.GetJobUnstoredStateParams{
			Namespace: fence.Namespace.String(), JobID: string(item.Receipt.Job), AttemptID: item.Receipt.Attempt,
			InvocationID: item.Receipt.Invocation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return job.ErrUnstoredNotReady
		}
		if err != nil {
			return fmt.Errorf("read expired recovery file: %w", err)
		}
		rec, convErr := unstoredReceiptOf(row)
		if convErr != nil {
			return convErr
		}
		if rec.Result != item.Receipt.Result || rec.SHA256 != item.Receipt.SHA256 ||
			rec.BlobKey != item.Receipt.BlobKey || rec.ItemKey != item.Receipt.ItemKey {
			return job.ErrUnstoredNotReady
		}
		now, err := databaseNow(ctx, q)
		if err != nil {
			return err
		}
		if rec.Reconciled.IsZero() || rec.ExpiresAt.IsZero() || rec.ExpiresAt.After(now) {
			return job.ErrUnstoredNotReady
		}
		n, err := q.DeleteExpiredJobUnstoredState(ctx, db.DeleteExpiredJobUnstoredStateParams{
			Namespace: fence.Namespace.String(), JobID: string(rec.Job), AttemptID: rec.Attempt,
			InvocationID: rec.Invocation, Result: rec.Result,
			NowMs: pgtype.Int8{Int64: codec.Millis(now), Valid: true},
		})
		if err != nil {
			return fmt.Errorf("delete expired recovery file: %w", err)
		}
		if n != 1 {
			return job.ErrUnstoredNotReady
		}
		if rec.Result == job.UnstoredKept {
			n, err = q.ShredUnstoredStateItemKey(ctx, db.ShredUnstoredStateItemKeyParams{
				ShreddedAtMs: codec.Millis(now), ID: string(rec.ItemKey), Namespace: fence.Namespace.String(),
				ScopeID: rec.WorkspaceID,
			})
			if err != nil {
				return fmt.Errorf("shred the item key of the recovery file: %w", err)
			}
			if n != 1 {
				return fmt.Errorf("%w: the item key of the recovery file", job.ErrUnstoredNotReady)
			}
		}
		out = rec

		return nil
	})
	if err != nil {
		return job.UnstoredReceipt{}, err
	}

	return out, nil
}

// recoveryFilesForHolds reads the recovery file dispositions of the held jobs
// in rows, in the release transaction.
//
//nolint:gocognit // The reader collects each disposition of the held jobs.
func recoveryFilesForHolds(
	ctx context.Context, q *db.Queries, ns string, rows []changehold.Row,
) ([]changehold.RecoveryFile, error) {
	names := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for i := range rows {
		jobID := rows[i].Hold.Job
		if _, ok := seen[jobID]; ok {
			continue
		}
		seen[jobID] = struct{}{}
		names = append(names, jobID)
	}
	slices.Sort(names)

	out := make([]changehold.RecoveryFile, 0, len(names))
	for _, jobID := range names {
		stored, err := q.ListJobUnstoredStates(ctx, db.ListJobUnstoredStatesParams{
			Namespace: ns, JobID: jobID,
		})
		if err != nil {
			return nil, fmt.Errorf("read recovery files of job %s: %w", jobID, err)
		}
		if len(stored) == 0 {
			out = append(out, changehold.RecoveryFile{
				Job: jobID, Attempt: "", Invocation: "", Step: "", Result: recoveryResultNone, Reason: "",
				Disposition: "no-file", StoredVersion: "", Size: nil, SHA256: "",
			})

			continue
		}
		for i := range stored {
			rec, convErr := unstoredReceiptOf(stored[i])
			if convErr != nil {
				return nil, convErr
			}
			disposition := "lost"
			if rec.Result == job.UnstoredKept {
				disposition = "kept"
				if rec.StoredVersionID != "" {
					disposition = "stored"
				}
			}
			out = append(out, changehold.RecoveryFile{
				Job: jobID, Attempt: rec.Attempt, Invocation: rec.Invocation, Step: rec.Step,
				Result: rec.Result, Reason: rec.Reason, Disposition: disposition,
				StoredVersion: rec.StoredVersionID, Size: rec.Size, SHA256: rec.SHA256,
			})
		}
	}

	return out, nil
}

// markRecoveryFilesReconciled marks the recovery files of the released jobs
// reconciled in the release transaction.
func markRecoveryFilesReconciled(
	ctx context.Context, q *db.Queries, ns string, ends []changehold.Hold, at time.Time,
) error {
	seen := make(map[string]struct{}, len(ends))
	for i := range ends {
		jobID := ends[i].Job
		if _, ok := seen[jobID]; ok {
			continue
		}
		seen[jobID] = struct{}{}
		_, err := q.MarkJobUnstoredStateReconciled(ctx, db.MarkJobUnstoredStateReconciledParams{
			ReconciledAtMs: pgtype.Int8{Int64: codec.Millis(at), Valid: true}, Namespace: ns, JobID: jobID,
		})
		if err != nil {
			return fmt.Errorf("mark recovery files of job %s reconciled: %w", jobID, err)
		}
	}

	return nil
}
