package workspace

import (
	"context"
	"errors"
	"fmt"
)

// CheckClientSerial checks the serial that the client declared for an upload
// under the live apply claim claimID. The server gives each merged version its
// own serial, so the serial of the client is compared only with the serials of
// the same claim.
//
// last is the client serial of the last committed upload under the claim, or
// nil when the claim has none. base is the serial of the base state version of
// the claim, or nil when the base is not a finalized version of the workspace.
// The serial must be higher than last or, for the first upload of the claim,
// higher than base. Else the error is a *StaleClientSerialError. A first upload
// with no base is ErrBaseSuperseded: no serial proves its order.
//
// The declare, the merge and the store each call it with values that they read
// themselves.
func CheckClientSerial(claimID string, serial int64, last, base *int64) error {
	floor := last
	if floor == nil {
		floor = base
	}

	if floor == nil {
		return fmt.Errorf("%w: the base of claim %s is not a version of the workspace", ErrBaseSuperseded, claimID)
	}

	if serial <= *floor {
		return &StaleClientSerialError{ClaimID: claimID, Serial: serial, Last: *floor, FromBase: last == nil}
	}

	return nil
}

// StaleClientSerialError is the refusal of an upload under an apply claim whose
// client serial is not higher than the last one of the claim: a replay or an
// older upload of the job. It matches ErrStaleSerial.
type StaleClientSerialError struct {
	// ClaimID is the ID of the claim.
	ClaimID string
	// Serial is the refused client serial.
	Serial int64
	// Last is the serial that the client serial must exceed.
	Last int64
	// FromBase reports that Last is the serial of the base: the claim has no
	// committed upload.
	FromBase bool
}

// Error reports the refused serial and the serial that it must exceed.
func (e *StaleClientSerialError) Error() string {
	source := "the last client serial"
	if e.FromBase {
		source = "the base serial"
	}

	return fmt.Sprintf("state serial %d is not higher than %s %d of claim %s", e.Serial, source, e.Last, e.ClaimID)
}

// Unwrap returns ErrStaleSerial.
func (*StaleClientSerialError) Unwrap() error { return ErrStaleSerial }

// checkFollows checks that a declared state may follow the current one: the
// lineage of current, and a serial that is high enough, unless forced. Under a
// live apply claim of the job of the request, the serial follows the claim. Any
// other write follows the serial of current.
func (s *Service) checkFollows(ctx context.Context, w Workspace, req declareRequest, current StateVersion) error {
	claim, live, err := s.declareClaim(ctx, w, req)
	if err != nil {
		return err
	}

	if !live {
		return req.in.follows(current)
	}

	if lineageErr := req.in.sameLineage(current); lineageErr != nil {
		return lineageErr
	}

	var base *int64

	if claim.LastClientSerial == nil {
		base, err = s.claimBaseSerial(ctx, w.ID, claim.Base, current)
		if err != nil {
			return err
		}
	}

	return CheckClientSerial(claim.ID, req.in.Serial, claim.LastClientSerial, base)
}

// declareClaim returns the claim whose client serials the declare req follows.
// The bool is false when the upload of the declared version does not merge
// under a live claim: the request has no job, the job has no claim on the
// workspace, its claim ended, or the write does not hold the workspace lock. A
// forced declare skips the serial check, so it reads no claim. A claim store
// that fails refuses the declare.
//
// It selects the claim as the upload does, so both check the same claim.
func (s *Service) declareClaim(ctx context.Context, w Workspace, req declareRequest) (Claim, bool, error) {
	var none Claim

	job := originFrom(ctx).Job
	holds := w.heldBy(req.holder) == nil

	if s.claims == nil || job == "" || req.in.Force || !holds {
		return none, false, nil
	}

	claim, found, err := s.claimForJob(ctx, w.ID, job)
	if err != nil {
		return none, false, err
	}

	if !found || claimEnded(&claim, s.clock()) {
		return none, false, nil
	}

	return claim, true, nil
}

// claimBaseSerial returns the serial of the base id of a claim on the workspace
// ws, or nil when the base is not a finalized version of ws. The base is often
// the current version, which needs no second read.
func (s *Service) claimBaseSerial(
	ctx context.Context, ws ID, id StateVersionID, current StateVersion,
) (*int64, error) {
	base := current

	if id != current.ID {
		var err error

		base, err = s.states.GetStateVersion(ctx, id)
		if errors.Is(err, ErrStateVersionNotFound) {
			return nil, nil //nolint:nilnil // No base is a value of the check, which refuses it.
		}

		if err != nil {
			return nil, fmt.Errorf("read the base of the claim: %w", err)
		}
	}

	if base.Workspace != ws || base.Status != StatusFinalized {
		return nil, nil //nolint:nilnil // No base is a value of the check, which refuses it.
	}

	return &base.Serial, nil
}

// checkUploadSerial checks the client serial of the pending version sv against
// the claim that its merge runs under. A forced upload skips the check.
//
// Defense in depth: the declare checks the serial too, and the store checks it
// again in the commit transaction. This check does not rely on them. It stays
// so that a version that was declared before another upload of the claim
// committed is refused before the merge stores a blob.
func (r *mergeClaimResolution) checkUploadSerial(sv StateVersion) error {
	if sv.Force {
		return nil
	}

	return CheckClientSerial(r.claim.ID, sv.Serial, r.claim.LastClientSerial, &r.merge.baseSerial)
}
