package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var _ remoterun.Store = (*Store)(nil)

// CreateConfigVersion implements remoterun.Store. The lock of the
// namespace row orders the count and the insert.
func (s *Store) CreateConfigVersion(ctx context.Context, cv remoterun.ConfigVersion, fence namespace.Fence) error {
	if err := remoterun.ValidateNewConfigVersion(&cv); err != nil {
		return fmt.Errorf("create configuration version: %w", err)
	}

	return s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		if err := lockWorkspaceForClaims(ctx, q, cv.Workspace, fence); err != nil {
			return err
		}

		waiting, err := q.CountPendingConfigVersions(ctx, db.CountPendingConfigVersionsParams{
			WorkspaceID: cv.Workspace.String(), NowMs: codec.Millis(cv.CreatedAt),
		})
		if err != nil {
			return fmt.Errorf("count pending configuration versions: %w", err)
		}

		if waiting >= remoterun.MaxPendingVersions {
			return remoterun.ErrTooManyVersions
		}

		err = q.InsertConfigVersion(ctx, db.InsertConfigVersionParams{
			ID:                string(cv.ID),
			WorkspaceID:       cv.Workspace.String(),
			CreatedBy:         cv.CreatedBy,
			CreatedAtMs:       codec.Millis(cv.CreatedAt),
			Speculative:       cv.Speculative,
			UploadDigest:      cv.Upload[:],
			UploadExpiresAtMs: codec.Millis(cv.UploadExpiresAt),
		})

		switch {
		case isUniqueViolation(err):
			return remoterun.ErrVersionExists
		case err != nil:
			return fmt.Errorf("insert configuration version: %w", err)
		}

		return nil
	})
}

// GetConfigVersion implements remoterun.Store.
func (s *Store) GetConfigVersion(ctx context.Context, id remoterun.ConfigVersionID) (remoterun.ConfigVersion, error) {
	if !id.Valid() {
		return remoterun.ConfigVersion{}, remoterun.ErrVersionNotFound
	}

	row, err := s.queries.GetConfigVersion(ctx, string(id))

	return configVersionOf(row, err)
}

// FinishConfigUpload implements remoterun.Store. The transaction holds
// the lock of the namespace row, so the second of two uploads reads the
// result of the first.
func (s *Store) FinishConfigUpload(
	ctx context.Context, u remoterun.Upload, fence namespace.Fence,
) (remoterun.ConfigVersion, error) {
	if !u.ID.Valid() {
		return remoterun.ConfigVersion{}, remoterun.ErrVersionNotFound
	}

	var out remoterun.ConfigVersion

	err := s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		cv, err := configVersionOf(q.GetLiveConfigVersion(ctx, db.GetLiveConfigVersionParams{
			ID: string(u.ID), Namespace: fence.Namespace.String(),
		}))
		if err != nil {
			return err
		}

		next, changed, err := cv.Finish(&u)
		if err != nil {
			return fmt.Errorf("finish configuration upload: %w", err)
		}

		out = next

		if !changed {
			return nil
		}

		rows, err := q.FinishConfigVersion(ctx, db.FinishConfigVersionParams{
			State:        string(next.Status),
			BodyMac:      next.BodyMAC[:],
			UploadedAtMs: codec.Millis(next.UploadedAt),
			FileSet:      next.FileSet,
			Reason:       next.Reason,
			ID:           string(next.ID),
		})
		if err != nil {
			return fmt.Errorf("update configuration version: %w", err)
		}

		// Defense in depth: the read above ran under the same lock and saw a
		// pending version. This check stays so that a second upload never
		// replaces the first when that lock changes.
		if rows != 1 {
			return remoterun.ErrUploadDenied
		}

		return nil
	})
	if err != nil {
		return remoterun.ConfigVersion{}, err
	}

	return out, nil
}

// CreateRemoteRun implements remoterun.Store.
func (s *Store) CreateRemoteRun(ctx context.Context, r remoterun.Run, fence namespace.Fence) error {
	if err := remoterun.ValidateNewRun(&r); err != nil {
		return fmt.Errorf("create remote run: %w", err)
	}

	return s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		if err := lockWorkspaceForClaims(ctx, q, r.Workspace, fence); err != nil {
			return err
		}

		cv, err := configVersionOf(q.GetLiveConfigVersion(ctx, db.GetLiveConfigVersionParams{
			ID: string(r.Config), Namespace: fence.Namespace.String(),
		}))
		if err != nil {
			return err
		}

		if cv.Workspace != r.Workspace {
			return remoterun.ErrVersionNotFound
		}

		if cv.Status != remoterun.ConfigUploaded {
			return remoterun.ErrVersionNotReady
		}

		rows, err := q.InsertRemoteRun(ctx, db.InsertRemoteRunParams{
			ID:                     string(r.ID),
			CreatedBy:              r.CreatedBy,
			CreatedAtMs:            codec.Millis(r.CreatedAt),
			Message:                r.Message,
			ConfigurationVersionID: string(r.Config),
			WorkspaceID:            r.Workspace.String(),
		})

		switch {
		case isUniqueViolation(err):
			return remoterun.ErrExists
		case err != nil:
			return fmt.Errorf("insert remote run: %w", err)
		case rows != 1:
			// Defense in depth: the checks above refuse such a version too. The
			// insert compares the workspace itself, so that a run never gets the
			// configuration of another workspace when a check above is lost.
			return remoterun.ErrVersionNotFound
		}

		return nil
	})
}

// GetRemoteRun implements remoterun.Store.
func (s *Store) GetRemoteRun(ctx context.Context, id remoterun.ID) (remoterun.Run, error) {
	if !id.Valid() {
		return remoterun.Run{}, remoterun.ErrNotFound
	}

	row, err := s.queries.GetRemoteRun(ctx, string(id))

	return remoteRunOf(row, err)
}

// ListRemoteRuns implements remoterun.Store.
func (s *Store) ListRemoteRuns(
	ctx context.Context, ws workspace.ID, page remoterun.Page,
) ([]remoterun.Run, int, error) {
	total, err := s.queries.CountRemoteRuns(ctx, ws.String())
	if err != nil {
		return nil, 0, fmt.Errorf("count remote runs: %w", err)
	}

	rows, err := s.queries.ListRemoteRuns(ctx, db.ListRemoteRunsParams{
		WorkspaceID: ws.String(), RowOffset: int64(max(page.Offset, 0)), RowLimit: int64(max(page.Limit, 0)),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list remote runs: %w", err)
	}

	out := make([]remoterun.Run, 0, len(rows))

	for i := range rows {
		r, rowErr := codec.RemoteRunFromRow(codec.RemoteRunRow(rows[i]))
		if rowErr != nil {
			return nil, 0, fmt.Errorf("read remote run: %w", rowErr)
		}

		out = append(out, r)
	}

	return out, int(total), nil
}

// EndRemoteRun implements remoterun.Store.
func (s *Store) EndRemoteRun(
	ctx context.Context, end remoterun.End, e audit.Entry, fence namespace.Fence,
) (remoterun.Run, error) {
	if err := remoterun.ValidateEnd(&end); err != nil {
		return remoterun.Run{}, fmt.Errorf("end remote run: %w", err)
	}

	if err := workspace.CheckClaimEntry(fence, e); err != nil {
		return remoterun.Run{}, fmt.Errorf("end remote run: %w", err)
	}

	var out remoterun.Run

	err := s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		r, err := remoteRunOf(q.GetLiveRemoteRun(ctx, db.GetLiveRemoteRunParams{
			ID: string(end.ID), Namespace: fence.Namespace.String(),
		}))
		if err != nil {
			return err
		}

		out = r

		if r.End != remoterun.NotEnded {
			return nil
		}

		rows, err := q.EndRemoteRun(ctx, db.EndRemoteRunParams{
			EndState: string(end.End), Reason: end.Reason, EndedAtMs: codec.Millis(end.At), ID: string(end.ID),
			JobID: end.ID.JobID(),
		})
		if err != nil {
			return fmt.Errorf("end remote run: %w", err)
		}

		// The read above saw a run with no end, under the lock of this
		// transaction. So the statement refuses only a run whose job exists.
		if rows != 1 {
			return remoterun.ErrHasJob
		}

		out.End, out.Reason, out.EndedAt = end.End, end.Reason, codec.FromMillis(codec.Millis(end.At))

		if _, err = appendAuditEntry(ctx, locked, e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
	if err != nil {
		return remoterun.Run{}, err
	}

	return out, nil
}

func configVersionOf(row db.ConfigurationVersion, err error) (remoterun.ConfigVersion, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return remoterun.ConfigVersion{}, remoterun.ErrVersionNotFound
	}

	if err != nil {
		return remoterun.ConfigVersion{}, fmt.Errorf("select configuration version: %w", err)
	}

	cv, err := codec.ConfigVersionFromRow(codec.ConfigVersionRow(row))
	if err != nil {
		return remoterun.ConfigVersion{}, fmt.Errorf("read configuration version: %w", err)
	}

	return cv, nil
}

func remoteRunOf(row db.RemoteRun, err error) (remoterun.Run, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return remoterun.Run{}, remoterun.ErrNotFound
	}

	if err != nil {
		return remoterun.Run{}, fmt.Errorf("select remote run: %w", err)
	}

	r, err := codec.RemoteRunFromRow(codec.RemoteRunRow(row))
	if err != nil {
		return remoterun.Run{}, fmt.Errorf("read remote run: %w", err)
	}

	return r, nil
}

// deleteRemoteRuns deletes the remote runs of the workspace id and then their
// configuration versions, for its purge.
func deleteRemoteRuns(ctx context.Context, q *db.Queries, id workspace.ID) error {
	if err := q.DeleteRemoteRunsOfWorkspace(ctx, id.String()); err != nil {
		return fmt.Errorf("delete remote runs of workspace: %w", err)
	}

	if err := q.DeleteConfigVersionsOfWorkspace(ctx, id.String()); err != nil {
		return fmt.Errorf("delete configuration versions of workspace: %w", err)
	}

	return nil
}
