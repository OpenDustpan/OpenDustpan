package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/job"
)

var _ jobstore.SweepCursors = jobRunner{s: nil}

// ArtifactSweepCursor implements jobstore.SweepCursors for the job store.
func (r jobRunner) ArtifactSweepCursor(ctx context.Context) (job.ID, error) {
	return r.s.ArtifactSweepCursor(ctx)
}

// SetArtifactSweepCursor implements jobstore.SweepCursors for the job store.
func (r jobRunner) SetArtifactSweepCursor(ctx context.Context, after job.ID) error {
	return r.s.SetArtifactSweepCursor(ctx, after)
}

// ArtifactSweepCursor keeps the place of the walk of the job artifact sweep. No row reads no
// place. A stored value that is not a job ID is job.ErrDamaged: the row is
// untrusted, as a restored row of another version or a damaged row can hold
// any text.
func (s *Store) ArtifactSweepCursor(ctx context.Context) (job.ID, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	after, err := s.queries.GetJobArtifactSweepCursor(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read the place of the job artifact sweep: %w", err)
	}

	// Defense in depth: SetArtifactSweepCursor stores only a job ID, and the
	// sweep checks the place again. This check stays so that the store does
	// not rely on either.
	if after != "" && !job.ValidID(job.ID(after)) {
		return "", fmt.Errorf("%w: the place of the job artifact sweep is not a job ID", job.ErrDamaged)
	}

	return job.ID(after), nil
}

// SetArtifactSweepCursor keeps the place of the walk of the job artifact sweep. It refuses a
// value that is not empty and not a job ID, and stores nothing then.
func (s *Store) SetArtifactSweepCursor(ctx context.Context, after job.ID) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if after != "" && !job.ValidID(after) {
		return fmt.Errorf("%w: the place of the job artifact sweep is not a job ID", job.ErrInvalid)
	}

	return s.inMinimumTx(ctx, func(q *db.Queries) error {
		err := q.SetJobArtifactSweepCursor(ctx, db.SetJobArtifactSweepCursorParams{
			AfterJobID: string(after), UpdatedAtMs: s.now().UnixMilli(),
		})
		if err != nil {
			return fmt.Errorf("store the place of the job artifact sweep: %w", err)
		}

		return nil
	})
}
