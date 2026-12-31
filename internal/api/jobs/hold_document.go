package jobs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/job"
)

// changeHoldResponse contains the time and a fixed reason code only.
type changeHoldResponse struct {
	OpenedAt time.Time `json:"openedAt"`
	Reason   string    `json:"reason"`
}

// fillChangeHold runs after job:read, only for the job being read. Reading
// one job does not grant access to other jobs that held the same unit.
func (h *Handler) fillChangeHold(ctx context.Context, j *job.Job, out *jobResponse) error {
	reader, ok := h.jobs.(changehold.JobReader)
	if !ok {
		return nil
	}

	out.ChangeHold = new(*changeHoldResponse)
	if !slices.ContainsFunc(j.Spec.Steps, func(s job.Step) bool { return s.ChangesResources }) {
		return nil
	}

	hold, err := reader.JobChangeHold(ctx, j.Spec.Unit.UnitID(), string(j.ID))
	if err != nil {
		return fmt.Errorf("read job change hold: %w", err)
	}
	if hold.OpenedAt.IsZero() && hold.Reason == "" && hold.AcceptedOutcome == "" {
		return nil
	}
	if hold.OpenedAt.IsZero() || !hold.Reason.Valid() || !changehold.ValidAcceptedOutcome(hold.AcceptedOutcome) {
		return changehold.ErrInvalid
	}

	*out.ChangeHold = &changeHoldResponse{OpenedAt: hold.OpenedAt, Reason: string(hold.Reason)}
	out.OutcomeCode = string(changehold.CauseEndNotConfirmed)
	// A restore can end the job synthetically or reopen a hold before a
	// signed finish. Only a result stored for this attempt is conclusive.
	out.Outcome = hold.AcceptedOutcome
	if out.Outcome == "" {
		out.Outcome = "unknown"
	}

	return nil
}
