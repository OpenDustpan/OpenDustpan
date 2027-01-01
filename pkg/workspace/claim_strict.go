package workspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// StrictCase names why an apply claim takes turns with every other claim of
// its workspace: the server cannot prove that the two are disjoint. It is
// empty for a claim that is compared by its addresses.
type StrictCase string

// Strict cases.
const (
	// StrictNone is a claim with no strict case.
	StrictNone StrictCase = ""
	// StrictDataSource is a claim whose stored plan reads a data source.
	StrictDataSource StrictCase = "data-source"
	// StrictDataSourceUnproven is a claim whose stored plan is missing or not
	// readable, so nothing proves that it reads no data source.
	StrictDataSourceUnproven StrictCase = "data-source-unproven"
	// StrictWholeWorkspace is the claim that the server makes for the apply of
	// a job. It holds every address, also an address that no plan names, so its
	// address set is empty. No one may read that empty set as "no address".
	StrictWholeWorkspace StrictCase = "whole-workspace"
)

// Valid reports whether c is a known case, or no case.
func (c StrictCase) Valid() bool {
	switch c {
	case StrictNone, StrictDataSource, StrictDataSourceUnproven, StrictWholeWorkspace:
		return true
	default:
		return false
	}
}

// claimPlans is the port that reads the stored plan of a runner job for its
// apply claim. It is not exported, because only the claim registry of the server
// uses it. An adapter runs the conformance suite of internal/claimplan.
type claimPlans interface {
	// ReadClaimPlan reads the newest stored plan of the job, which must be on the
	// workspace ws of the namespace ns. It returns the ID of the plan, and whether
	// the plan reads a data source, in any module.
	//
	// It reports no data source only for a complete plan that holds managed
	// resources alone. Every other answer is an error, with the ID of the plan
	// that it could not read, or an empty ID for no plan. An error that matches
	// namespace.ErrUnavailable with an empty ID says nothing about the plan. The
	// registry treats every other error that is not the end of ctx as a plan that
	// reads a data source.
	ReadClaimPlan(ctx context.Context, ns namespace.Name, ws ID, jobID string) (string, bool, error)
}

// claimProof is what the stored plan of a job proves for its claim.
type claimProof struct {
	// planID is the ID of the plan that the server read, or empty for none.
	planID string
	// strict is the strict case of the claim.
	strict StrictCase
}

// proofOf reads the stored plan of the job for its claim. A claim with no job,
// of the local wrapper, has no stored plan and no case here: the upload refuses
// its data sources. The error is the end of ctx, or a job store that does not
// answer: the claim would then name no plan, and the caller tries again.
//
// Every other failure is a case and not an error: a registry with no plan
// reader, a job with no plan and a plan that the server cannot read prove
// nothing, so the claim takes turns. The claim names the plan that the server
// could not read, so that it holds for that plan alone. The reader logs why it
// read no plan.
func (r *ClaimRegistry) proofOf(ctx context.Context, w Workspace, jobID string) (claimProof, error) {
	unproven := claimProof{planID: "", strict: StrictDataSourceUnproven}

	if jobID == "" {
		return claimProof{planID: "", strict: StrictNone}, nil
	}

	if r.plans == nil {
		return unproven, nil
	}

	planID, readsData, err := r.plans.ReadClaimPlan(ctx, w.Ref.Namespace, w.ID, jobID)

	switch {
	case ctx.Err() != nil:
		return unproven, fmt.Errorf("read the plan of job %s: %w", jobID, ctx.Err())
	case planID == "" && errors.Is(err, namespace.ErrUnavailable):
		return unproven, fmt.Errorf("read the plan of job %s: %w", jobID, err)
	default:
		return claimProof{planID: planID, strict: strictCaseOf(planID, readsData, err)}, nil
	}
}

// strictCaseOf returns the case of an answer of the plan reader. An error is an
// answer: a plan that the server cannot read proves nothing.
func strictCaseOf(planID string, readsData bool, err error) StrictCase {
	switch {
	case err != nil:
		return StrictDataSourceUnproven
	case planID == "":
		// Defense in depth: the reader answers with an error for a job with no
		// plan. This check does not rely on it, so that a claim that names no
		// plan always takes turns.
		return StrictDataSourceUnproven
	case readsData:
		return StrictDataSource
	default:
		return StrictNone
	}
}

// ErrClaimPlanChanged reports that the plan of a job changed while the job
// registered a claim. Nothing is stored and nothing ends. The caller sends the
// registration again, and the server reads the newest plan.
var ErrClaimPlanChanged = errors.New("the plan of the job changed during the registration")

// supersededBy reports whether c is a live claim of the job that registers now
// with proof, for another plan than the plan of proof. It does not say which
// plan is newer: the plan was read before the transaction, so
// ClaimTx.EndSuperseded reads the newest plan again.
func (c *Claim) supersededBy(jobID string, proof claimProof) bool {
	return c.JobID == jobID && c.State == ClaimAccepted && c.PlanID != proof.planID
}

// ValidClaimPlan reports whether the plan ID and the strict case of a claim
// agree with its job. A claim with no job has neither. A claim of a job names
// the newest plan of the job, or has a case that holds without a plan:
// StrictDataSourceUnproven, or StrictWholeWorkspace for a phase with no plan.
func ValidClaimPlan(c *Claim) bool {
	if c.JobID == "" {
		return c.PlanID == "" && c.StrictCase == StrictNone
	}

	return c.PlanID != "" || c.StrictCase == StrictDataSourceUnproven || c.StrictCase == StrictWholeWorkspace
}

// ValidClaimBase reports whether the base of a claim is explicit: a state
// version, or the mark that the workspace had no state. Only a claim of the
// whole workspace can have the mark.
func ValidClaimBase(c *Claim) bool {
	return (c.Base == "") == c.NoState && (!c.NoState || c.StrictCase == StrictWholeWorkspace)
}

// HoldsWhole reports whether c is the live claim of the whole workspace that the
// job jobID holds for the plan planID. An empty jobID holds none.
func (c *Claim) HoldsWhole(jobID, planID string) bool {
	return jobID != "" && c.JobID == jobID && c.State == ClaimAccepted &&
		c.StrictCase == StrictWholeWorkspace && c.PlanID == planID
}

// LeaseEnded reports whether c is an accepted claim whose lease ended at or before
// at. The sweep did not end it yet, and it holds nothing. A claim with no lease does
// not end this way.
func (c *Claim) LeaseEnded(at time.Time) bool {
	return c.State == ClaimAccepted && !c.LeaseEndsAt.IsZero() && !c.LeaseEndsAt.After(at)
}

// checkNewClaimCase refuses a new claim with an unknown case, and one whose
// plan does not agree with its job.
func checkNewClaimCase(c *Claim) error {
	if !c.StrictCase.Valid() || !c.RefusalCase.Valid() {
		return fmt.Errorf("%w: unknown strict case", ErrClaimInvalid)
	}

	if !ValidClaimPlan(c) {
		return fmt.Errorf("%w: a claim of a job names its plan or takes turns, and another claim does neither",
			ErrClaimInvalid)
	}

	return nil
}

// strictConflict returns the case for which the live claim and the claim that
// a job registers take turns, or StrictNone. The case of the new claim comes
// first, because it tells the caller why its own claim cannot run now.
func strictConflict(live *Claim, registering StrictCase) StrictCase {
	if registering != StrictNone {
		return registering
	}

	return live.StrictCase
}

// checkStrictBase refuses a strict claim whose base is not the current state
// version of the workspace. The upload of a strict claim commits its whole
// document, so an older base would remove the change of a later version. It
// reads the current version under the claim lock.
func checkStrictBase(ctx context.Context, tx ClaimTx, strict StrictCase, base StateVersionID) error {
	if strict == StrictNone {
		return nil
	}

	current, _, err := tx.CurrentVersion(ctx)
	if err != nil {
		return fmt.Errorf("read the current state version: %w", err)
	}

	if current != base {
		return &TouchedBaseError{Version: current}
	}

	return nil
}
