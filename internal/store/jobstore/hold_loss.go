package jobstore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// ReportLeaseLoss records only the safety signal from a verified runner.
// The caller has authenticated the holder and rejected the claimed success.
// Keep both the operation and the job untouched, with no accepted result.
func (s *Store) ReportLeaseLoss(ctx context.Context, pc job.PhaseClaim) error {
	return s.run.Write(ctx, pc.Fence, func(tx Tx) error {
		row, found, err := tx.Job(ctx, pc.Job)
		if err != nil {
			return err
		}
		if !found || row.Namespace != pc.Fence.Namespace {
			return job.ErrNotFound
		}
		j, err := jobOf(&row)
		if err != nil {
			return err
		}
		if !runsPhase(&j, pc) {
			return job.LostClaim(&j)
		}
		if claimErr := tx.CheckClaim(ctx, pc.Claim); claimErr != nil {
			return fmt.Errorf("check reported lease loss: %w: %w", job.ErrClaimLost, claimErr)
		}
		if !beganUnder(&j, pc.Claim.Token) {
			return nil
		}
		in := changehold.Opening{
			Candidate: changehold.Candidate{
				Key:         holdKey(&j, pc.Phase),
				NamespaceID: row.NamespaceID.String(),
				Tool:        j.Spec.Unit.Tool(),
			},
			Unit:  j.Spec.Unit,
			Fence: pc.Fence,
		}
		return openReportedLoss(ctx, tx, in, &pc)
	})
}

func openReportedLoss(ctx context.Context, tx Tx, in changehold.Opening, pc *job.PhaseClaim) error {
	h, found, err := tx.HoldForOpening(ctx, in)
	if err != nil || !found {
		return err
	}
	if h == nil || h.Operation != string(pc.Claim.Operation) || h.Token != pc.Claim.Token {
		return job.ErrClaimLost
	}
	now, err := tx.Now(ctx)
	if err != nil {
		return err
	}
	actor, ok := holdActor()
	if !ok {
		return identity.ErrDenied
	}
	e := holdOpening{key: in.Candidate.Key, unit: in.Unit, at: now, by: actor.Subject, code: changehold.OpenLeaseLost}
	_, err = e.open(ctx, tx)
	return err
}
