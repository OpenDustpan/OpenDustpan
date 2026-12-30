package jobstore

import (
	"context"

	"opendustpan.org/opendustpan/internal/changehold"
)

var _ changehold.JobReader = (*Store)(nil)

// JobChangeHold implements changehold.JobReader. Only show a recorded
// opening, never the transient hold that protects a live apply.
func (s *Store) JobChangeHold(ctx context.Context, unitID, jobID string) (changehold.JobHold, error) {
	var out changehold.JobHold

	err := s.run.Read(ctx, func(tx Tx) error {
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		rows, err := tx.StandingHolds(ctx, unitID, now)
		if err != nil {
			return err
		}

		out, err = jobOpening(rows, unitID, jobID)
		return err
	})

	return out, err
}

func jobOpening(rows []changehold.Row, unitID, jobID string) (changehold.JobHold, error) {
	for i := range rows {
		h := &rows[i].Hold
		if h.UnitID != unitID || h.Job != jobID {
			continue
		}
		if err := h.Validate(); err != nil {
			return changehold.JobHold{}, err
		}
		if !h.OpenedAt.IsZero() && !h.Ended() {
			return changehold.JobHold{OpenedAt: h.OpenedAt, Reason: h.OpenCode}, nil
		}
	}
	var none changehold.JobHold

	return none, nil
}
