package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/pkg/identity"
)

// uploadWhole stores the upload of the job that holds the claim of the whole
// workspace. It stores the bytes that the job sent, and changes nothing in them:
// no other writer can commit while the claim is live, so there is nothing to
// merge. A state that the client encrypted, another provider, a replacement, a
// delete, a data resource and an output are all part of the document.
//
// The apply changed real resources before this call, so a refusal here loses their
// state. It refuses only what the plain upload refuses too, a document with
// another lineage or serial than its declare, a claim that is not live, and a
// current version that this attempt of the job did not make.
func (s *Service) uploadWhole(
	ctx context.Context, sv StateVersion, claim *Claim, content io.Reader,
) (StateVersion, error) {
	if sv.Force {
		return StateVersion{}, fmt.Errorf("%w: a job cannot force a whole-workspace upload", ErrJobWrite)
	}
	cur, err := s.currentOrNone(ctx, sv.Workspace)
	if err != nil {
		return StateVersion{}, err
	}

	if curErr := checkWholeCurrent(claim, cur, sv.Attempt()); curErr != nil {
		return StateVersion{}, curErr
	}

	held, err := s.storeHeld(ctx, sv, content, claim.ID)
	if err != nil {
		return StateVersion{}, err
	}

	expect := StateVersionID("")
	if cur != nil {
		expect = cur.ID
	}

	if bodyErr := checkWholeBody(&sv, &held.body, cur); bodyErr != nil {
		return StateVersion{}, errors.Join(bodyErr, s.deleteOnCleanup(ctx, held.workspace, held.version.Content))
	}

	return s.commitForClaim(ctx, &claimCommit{
		workspace: held.workspace, fence: held.fence, version: held.version,
		expect: expect, changed: nil, claim: claim,
	})
}

// currentOrNone returns the current state version of the workspace, or nil when it
// has no state yet.
func (s *Service) currentOrNone(ctx context.Context, ws ID) (*StateVersion, error) {
	var none *StateVersion

	cur, err := s.states.CurrentStateVersion(ctx, ws)

	switch {
	case errors.Is(err, ErrNoState):
		return none, nil
	case err != nil:
		return none, fmt.Errorf("current state of %s: %w", ws, err)
	default:
		return &cur, nil
	}
}

// checkWholeCurrent refuses the write of the job of a claim of the whole workspace
// when the state is not what the job read: the base of the claim, no state when the
// claim has the mark for it, or a version that this attempt of the job made. A
// runner that took the phase over does not know what the attempt before it made, so
// it cannot replace that state.
//
// Defense in depth: a live claim lets no other writer commit. This check does not
// rely on the store that keeps this rule; it stays so that a version from another
// writer is never replaced.
func checkWholeCurrent(claim *Claim, cur *StateVersion, attempt identity.JobAttempt) error {
	if cur == nil {
		if claim.NoState && claim.Base == "" {
			return nil
		}

		return fmt.Errorf("%w: the workspace has no state, and claim %s has a base", ErrBaseSuperseded, claim.ID)
	}

	if cur.Workspace != claim.WorkspaceID {
		return fmt.Errorf("%w: current version of another workspace", ErrBaseSuperseded)
	}

	if !claim.NoState && cur.ID == claim.Base {
		return nil
	}

	if jobHolds(claim, cur.Origin.Job) && attempt.Known() && cur.Attempt() == attempt {
		return nil
	}

	return fmt.Errorf("%w: version %s is current, and this attempt of the job of claim %s did not read or make it",
		ErrBaseSuperseded, cur.ID, claim.ID)
}

// checkWholeBody compares the stored document with its declare and with the current
// version. The lineage and the serial of the declare are the ones that the store
// checks, so a document with other values would pass that check unseen.
func checkWholeBody(sv *StateVersion, body *uploadedBody, cur *StateVersion) error {
	if body.lineage != sv.Lineage || body.serial != sv.Serial {
		return fmt.Errorf("%w: the document has another lineage or serial than its declare", errBadState)
	}

	// Defense in depth: refuse a different lineage here even if the
	// declaration or the store omits its own lineage check.
	if cur != nil && cur.Lineage != "" && sv.Lineage != cur.Lineage {
		return fmt.Errorf("%w: the upload has another lineage than version %s", ErrLineageMismatch, cur.ID)
	}

	return nil
}

// readWhole returns the state that the job of a claim of the whole workspace reads:
// the current version. It is the base of the claim until the job stores a state, and
// then the state of the job, so that a later command of the same phase reads what the
// earlier one made. A workspace with no state answers ErrNoState.
func (s *Service) readWhole(ctx context.Context, claim *Claim) (StateVersion, error) {
	cur, err := s.Current(ctx, claim.WorkspaceID)

	switch {
	case errors.Is(err, ErrNoState):
		return StateVersion{}, checkWholeRead(claim, nil)
	case err != nil:
		return StateVersion{}, err
	}

	if readErr := checkWholeRead(claim, &cur); readErr != nil {
		return StateVersion{}, readErr
	}

	if cur.ID != claim.Base {
		attempt := attemptFrom(WithJob(ctx, claim.JobID))
		if !attempt.Known() || cur.Attempt() != attempt {
			return StateVersion{}, fmt.Errorf("%w: current version belongs to a different attempt", ErrBaseSuperseded)
		}
	}
	return cur, nil
}

// checkWholeRead refuses to give the job of a claim of the whole workspace a current
// version that is not the base of the claim and that this job did not make. A cur
// of nil is no state: that is ErrNoState for a claim that has the mark for it.
//
// Defense in depth: a live claim lets no other writer commit. This check does not
// rely on the store that keeps this rule; it stays so that the job never reads the
// state of another writer or of another workspace.
func checkWholeRead(claim *Claim, cur *StateVersion) error {
	switch {
	case cur == nil && claim.NoState:
		return ErrNoState
	case cur == nil:
		return fmt.Errorf("%w: the workspace has no state, and claim %s has a base", ErrBaseSuperseded, claim.ID)
	}

	based := !claim.NoState && cur.ID == claim.Base
	if cur.Workspace != claim.WorkspaceID || cur.Status != StatusFinalized ||
		(!based && !jobHolds(claim, cur.Origin.Job)) {
		return fmt.Errorf(
			"%w: version %s is current and is not the base of claim %s",
			ErrBaseSuperseded,
			cur.ID,
			claim.ID,
		)
	}

	return nil
}

// wholeWriteDenial reports the end of the admitted claim when the job lost
// permission during the body. The job denial stays if that claim still lives.
// Do not join the denial to ErrClaimEnded. Adapters would return 403 first.
func (s *Service) wholeWriteDenial(ctx context.Context, sv *StateVersion, claimID string, denied error) error {
	if claimID == "" || !errors.Is(denied, identity.ErrDenied) {
		return denied
	}
	claim, found, err := s.claimForJob(ctx, sv.Workspace, sv.Origin.Job)
	if err != nil {
		return err
	}
	now, err := s.leaseTime(ctx, claim)
	if err != nil {
		return err
	}
	if !found || claim.ID != claimID || claimEnded(&claim, now) {
		return fmt.Errorf("%w: claim %s", ErrClaimEnded, claimID)
	}
	return denied
}
