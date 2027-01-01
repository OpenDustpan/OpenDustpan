package jobstore

import (
	"context"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/job"
)

var _ changehold.JobReader = (*Store)(nil)

// recordHoldResult follows validation of the durable claim and settlement
// of the hold in the phase transaction. A restore can combine a newer
// opening with an older job. Neither its state nor the reason for the
// opening proves what the holder of this particular claim reported.
func recordHoldResult(ctx context.Context, tx Tx, a *applied) error {
	end := a.req.change.End
	if end == nil || !end.Reported {
		return nil
	}

	state := a.next.State
	success := state == job.StateSucceeded && end.Kind == job.EndComplete
	failure := state == job.StateFailed && end.Kind == job.EndFail
	if (!success && !failure) || !changesOf(a.cur).began {
		return nil
	}

	return tx.RecordHoldResult(ctx, holdKey(a.cur, a.cur.Current), end.Claim, state)
}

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
			if !changehold.ValidAcceptedOutcome(rows[i].AcceptedOutcome) {
				return changehold.JobHold{}, changehold.ErrInvalid
			}

			return changehold.JobHold{
				OpenedAt:        h.OpenedAt,
				Reason:          h.OpenCode,
				AcceptedOutcome: rows[i].AcceptedOutcome,
			}, nil
		}
	}
	var none changehold.JobHold

	return none, nil
}
