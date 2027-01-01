package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// WholeUnitHeldError reports a write to a workspace whose whole unit a live
// claim of a runner job holds. It matches ErrWholeUnitLocked.
type WholeUnitHeldError struct {
	// Claim is the ID of the live claim, and Job is its job.
	Claim string
	Job   string
	// Case is the strict case of the claim, or StrictNone for a claim that holds
	// the workspace only against a write with no job.
	Case StrictCase
}

// Error implements error.
func (e *WholeUnitHeldError) Error() string {
	if e.Case == StrictNone {
		return fmt.Sprintf(
			"%s: local run without a job credential while the apply of job %s runs",
			ErrWholeUnitLocked,
			e.Job,
		)
	}

	return fmt.Sprintf("%s: claim %s of job %s takes turns, case %s", ErrWholeUnitLocked, e.Claim, e.Job, e.Case)
}

// Unwrap makes the error match ErrWholeUnitLocked.
func (e *WholeUnitHeldError) Unwrap() error { return ErrWholeUnitLocked }

// refuseDuringStrictClaim refuses a write of the workspace that does not commit
// under its claim, while a strict claim is live. jobID is the job of the write,
// or empty, and attempt is its attempt. The upload of a strict claim commits its whole document, so the write
// of another caller would be lost or would replace the state under a running
// apply.
//
// The job of the claim itself can write its whole state, through the HTTP backend
// or without the workspace lock: no other claim is live, and its apply changed
// real resources that the state must hold. The current version must then be the
// base of the claim or a version of the job.
//
// Defense in depth: the finalize of the store refuses the write of another job in
// its transaction. This check does not rely on it; it stays so that a write is
// refused before its body is read, also with a store that skips the check. The
// store checks the expected parent again under an exclusive claim. The
// lock, serial and lineage checks still apply.
func (s *Service) refuseDuringStrictClaim(
	ctx context.Context, ws ID, jobID string, attempt identity.JobAttempt,
) error {
	_, err := s.strictWriteClaim(ctx, ws, jobID, attempt)
	return err
}

// strictWriteClaim captures the exclusive claim and its expected parent before
// the request body streams. The transaction must still see both at commit.
func (s *Service) strictWriteClaim(
	ctx context.Context,
	ws ID,
	jobID string,
	attempt identity.JobAttempt,
) (*ClaimFinalize, error) {
	var none *ClaimFinalize
	if s.claims == nil {
		return none, nil
	}
	claims, err := s.claims.ListClaims(ctx, ws)
	if err != nil {
		return none, fmt.Errorf("list claims of %s: %w", ws, err)
	}
	now, err := s.leaseTime(ctx, claims...)
	if err != nil {
		return none, err
	}
	held := liveStrictClaim(claims, ws, now)
	if held == nil {
		return none, refuseEndedWhole(claims, ws, jobID, now)
	}
	if !jobHolds(held, jobID) {
		return none, &WholeUnitHeldError{Claim: held.ID, Job: held.JobID, Case: held.StrictCase}
	}
	cur, err := s.currentOrNone(ctx, ws)
	if err != nil {
		return none, err
	}
	if held.StrictCase == StrictWholeWorkspace {
		if err := checkWholeCurrent(held, cur, attempt); err != nil {
			return none, err
		}
		var expected StateVersionID
		if cur != nil {
			expected = cur.ID
		}
		return &ClaimFinalize{
			Expect:       expected,
			ClaimID:      held.ID,
			AllAddresses: true,
			Addresses:    nil,
			Now:          time.Time{},
		}, nil
	}
	if cur == nil {
		return none, fmt.Errorf("%w: the workspace has no state", ErrBaseSuperseded)
	}
	return none, checkStrictCurrent(held, cur)
}

// refuseEndedWhole keeps a job whose claim ended off the plain HTTP path.
// Claims are listed in acceptance order. Only the latest one applies.
func refuseEndedWhole(claims []Claim, ws ID, jobID string, now time.Time) error {
	for i := len(claims) - 1; i >= 0; i-- {
		c := &claims[i]
		if c.WorkspaceID == ws && jobHolds(c, jobID) && c.State != ClaimRefused {
			if c.StrictCase == StrictWholeWorkspace && claimEnded(c, now) {
				return fmt.Errorf("%w: claim %s", ErrClaimEnded, c.ID)
			}
			break
		}
	}
	return nil
}

// jobHolds reports whether jobID is the job of the claim.
//
// Defense in depth: a strict claim always has a job, so an empty jobID never
// equals its job. The check of the empty jobID does not rely on the registry; it
// stays so that a damaged claim with no job never lets a write with no job pass.
func jobHolds(claim *Claim, jobID string) bool {
	return jobID != "" && claim.JobID == jobID
}

// liveStrictClaim returns the strict claim that holds the workspace ws at now, or
// nil. A refused claim, an ended claim and a claim of another workspace hold
// nothing.
func liveStrictClaim(claims []Claim, ws ID, now time.Time) *Claim {
	for i := range claims {
		c := &claims[i]
		if c.StrictCase != StrictNone && c.WorkspaceID == ws && c.State == ClaimAccepted && !claimEnded(c, now) {
			return c
		}
	}

	return nil
}

// checkStrictCurrent refuses the write of the job of a strict claim when another
// write changed the state after the base of the claim. The current version must
// be the base, or a version that the job of the claim made: one apply can upload
// its state more than once.
func checkStrictCurrent(claim *Claim, cur *StateVersion) error {
	if cur.Workspace != claim.WorkspaceID {
		return fmt.Errorf("%w: current version of another workspace", ErrBaseSuperseded)
	}

	if cur.ID == claim.Base || jobHolds(claim, cur.Origin.Job) {
		return nil
	}

	return fmt.Errorf("%w: version %s is current and is not the base of claim %s", ErrBaseSuperseded, cur.ID, claim.ID)
}

// strictDocument returns the state document that the upload of a strict claim
// commits, and the managed instances that the upload changed. The data
// resources, the outputs and every other top-level member come from the
// upload. A managed instance comes from the upload when the claim names it. A
// change of another managed instance is ErrOutsideClaim. The members
// that refreshedMembers and configuredMembers name are no change. The serial is the
// next one of the current state.
//
// The managed instances are compared with the base and not with the current
// state: checkStrictCurrent proves that only the job of the claim wrote after
// the base, and a later upload of one apply replaces an earlier one.
func strictDocument(cm claimMerge, docs mergeDocs, upload map[string]any) (map[string]any, map[string]struct{}, error) {
	if err := checkStrictDocs(cm, docs, upload); err != nil {
		return nil, nil, err
	}

	base, err := splitResources(docs.base)
	if err != nil {
		return nil, nil, err
	}

	up, err := splitResources(upload)
	if err != nil {
		return nil, nil, err
	}

	if providerChanged(base.managed, up.managed) {
		return nil, nil, fmt.Errorf("%w: the upload changes the provider of a managed resource", ErrWholeUnitLocked)
	}

	merged := up.data
	maps.Copy(merged, base.managed)

	v := mergeViews{
		base: base.managed, cur: base.managed, upload: up.managed,
		allowed: claimAddresses(cm.claim), changed: map[string]struct{}{}, merged: merged, again: false,
	}

	for _, set := range []map[string]map[string]any{base.managed, up.managed} {
		for b := range set {
			if mergeErr := v.mergeBase(b); mergeErr != nil {
				return nil, nil, mergeErr
			}
		}
	}

	out, err := cloneObject(upload)
	if err != nil {
		return nil, nil, err
	}

	serial, err := stateSerial(docs.cur)
	if err != nil {
		return nil, nil, err
	}

	out[resourcesMemberName] = orderedResources(upload, docs.base, v.merged)
	out[stateKeySerial] = json.Number(strconv.FormatInt(serial+1, 10))

	return out, v.changed, nil
}

// checkStrictDocs refuses the documents of a strict upload that cannot be
// compared: another serial of the base, another lineage and an encrypted
// envelope. A forced upload gets the same checks: a strict claim commits the
// whole document, so nothing else would refuse the state of another workspace.
func checkStrictDocs(cm claimMerge, docs mergeDocs, upload map[string]any) error {
	if err := checkBaseSerial(cm, docs.base); err != nil {
		return err
	}

	if err := checkLineagePair(docs.base, docs.cur); err != nil {
		return err
	}

	if stateLineage(upload) != stateLineage(docs.cur) {
		return fmt.Errorf("%w: the upload has another lineage", ErrWholeUnitLocked)
	}

	if slices.ContainsFunc([]map[string]any{docs.base, docs.cur, upload}, hasEncryptedEnvelope) {
		return fmt.Errorf("%w: the client encrypted the state", ErrWholeUnitLocked)
	}

	return nil
}

// resourceSplit holds the resources of a state document by their address.
type resourceSplit struct {
	managed map[string]map[string]any
	data    map[string]map[string]any
}

// splitResources splits the resources of a document into managed and data
// resources. A resource that it cannot name, a mode that it does not know and
// an address that occurs two times are errors: each could hide a change from
// the check of the claim.
func splitResources(doc map[string]any) (resourceSplit, error) {
	out := resourceSplit{managed: map[string]map[string]any{}, data: map[string]map[string]any{}}

	entries, skipped := tofuStateResources(doc)
	if skipped {
		return out, fmt.Errorf("%w: %s", errBadState, resourcesMemberName)
	}

	for _, e := range entries {
		var set map[string]map[string]any

		switch tofuField(e.obj, modeFieldName) {
		case "managed":
			set = out.managed
		case modeData:
			set = out.data
		default:
			return out, fmt.Errorf("%w: a resource has an unknown mode", errBadState)
		}

		if err := checkTofuInstanceShapes(e.obj, nil); err != nil {
			return out, fmt.Errorf("%w: %w", errBadState, err)
		}

		b := tofuResourceBase(e.obj)
		_, managed := out.managed[b]
		_, data := out.data[b]

		if managed || data {
			return out, fmt.Errorf("%w: a resource address occurs two times", errBadState)
		}

		set[b] = e.obj
	}

	return out, nil
}
