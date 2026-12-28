package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CreateUploadAttempt reserves the item and both intended keys in one transaction.
func (s *Store) CreateUploadAttempt(ctx context.Context, fence namespace.Fence, a jobstore.UploadAttempt) error {
	if !a.Valid() {
		return jobstore.ErrInvalidUpload
	}
	return s.withUploadOwner(ctx, fence, a.Owner, func(q *db.Queries) error {
		count, err := q.InsertUploadAttempt(ctx, db.InsertUploadAttemptParams{
			NamespaceID: a.Owner.NamespaceID.String(),
			WorkspaceID: a.Owner.WorkspaceID.String(),
			AttemptID:   a.Owner.AttemptID,
			DisplayKey:  a.DisplayKey.String(),
			ApplyKey:    a.ApplyKey.String(),
			CreatedAtMs: a.CreatedAtMs,
		})
		if err != nil {
			return fmt.Errorf("insert plan upload attempt: %w", err)
		}
		if count != 1 {
			return jobstore.ErrUploadTaken
		}
		return nil
	})
}

// GetUploadAttempt reconciles an uncertain insert by the original owner.
func (s *Store) GetUploadAttempt(
	ctx context.Context,
	fence namespace.Fence,
	owner jobstore.UploadOwner,
) (jobstore.UploadAttempt, error) {
	var result jobstore.UploadAttempt
	err := s.withUploadOwner(ctx, fence, owner, func(q *db.Queries) error {
		row, err := q.GetUploadAttempt(ctx, db.GetUploadAttemptParams{
			NamespaceID: owner.NamespaceID.String(),
			WorkspaceID: owner.WorkspaceID.String(),
			AttemptID:   owner.AttemptID,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return jobstore.ErrUploadMissing
		}
		if err != nil {
			return fmt.Errorf("select plan upload attempt: %w", err)
		}
		result = jobstore.UploadAttempt{
			Owner: jobstore.UploadOwner{
				NamespaceID: namespace.ID(row.NamespaceID),
				WorkspaceID: workspace.ID(row.WorkspaceID),
				AttemptID:   row.AttemptID,
			},
			DisplayKey:  blob.Key(row.DisplayKey),
			ApplyKey:    blob.Key(row.ApplyKey),
			CreatedAtMs: row.CreatedAtMs,
		}
		// Defense in depth: the insert checks the keys too. This check does not
		// rely on it, because another version or a manual change can write the row.
		if !result.Valid() {
			return jobstore.ErrInvalidUpload
		}
		return nil
	})
	if err != nil {
		return jobstore.UploadAttempt{}, err
	}
	return result, nil
}

// withUploadOwner checks live membership under the namespace fence before
// touching the attempt table. Neither a workspace name nor a key grants access.
func (s *Store) withUploadOwner(
	ctx context.Context,
	fence namespace.Fence,
	owner jobstore.UploadOwner,
	fn func(*db.Queries) error,
) error {
	// Defense in depth: the query below compares the IDs too. This check does
	// not rely on it and refuses a malformed ID before any statement.
	if !owner.Valid() {
		return jobstore.ErrInvalidUpload
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		_, err := q.CheckUploadWorkspace(ctx, db.CheckUploadWorkspaceParams{
			Namespace:   fence.Namespace.String(),
			NamespaceID: owner.NamespaceID.String(),
			WorkspaceID: owner.WorkspaceID.String(),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return workspace.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("select workspace of plan upload: %w", err)
		}
		return fn(q)
	})
	return jobstore.UploadError(err)
}
