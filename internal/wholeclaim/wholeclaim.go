// Package wholeclaim makes the claim of a whole workspace for the apply of a job. A
// store calls it in the transaction that gives the phase to a runner.
package wholeclaim

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ErrBase reports a claim of the whole workspace that names no base,
// or a base next to the mark that the workspace has no state.
var ErrBase = errors.New("a claim of the whole workspace names its base, or that there is no state yet")

// ErrEncryptionUnknown reports a workspace whose store does not know whether the client
// encrypted the current state, for example after a restore of a portable backup.
var ErrEncryptionUnknown = errors.New("the server does not know whether the client encrypted the state")

// Request asks for the claim of a whole workspace for the apply of one job.
// Every value comes from a stored row, and never from a runner.
type Request struct {
	// JobID is the job whose phase starts to change the workspace.
	JobID string
	// PlanID is the stored plan that the job applies. It is empty for a phase
	// with no plan, such as a refresh.
	PlanID string
	// Base is the state version that the plan read. It is empty when NoState
	// is set.
	Base workspace.StateVersionID
	// NoState is set when the plan found a workspace with no state.
	NoState bool
	// At is the time of the claim on the clock of the store.
	At time.Time
}

// HeldError is the refusal of a claim of the whole workspace: another
// holder has a live claim on it. It matches workspace.ErrClaimOverlap.
type HeldError struct {
	// Claim is the ID of the live claim.
	Claim string
	// Job is the job of the live claim, or empty for the local wrapper.
	Job string
	// Holder is the subject that registered the live claim.
	Holder string
}

// Error names the live claim.
func (e *HeldError) Error() string {
	return fmt.Sprintf("%s: claim %s of %s holds the workspace", workspace.ErrClaimOverlap, e.Claim, e.Holder)
}

// Is reports whether the target is workspace.ErrClaimOverlap.
func (e *HeldError) Is(target error) bool { return target == workspace.ErrClaimOverlap }

// LockedError reports that a tool or a person holds the lock of the
// workspace. It matches workspace.ErrClaimLocked.
type LockedError struct {
	// Holder is the subject that holds the lock.
	Holder string
}

// Error names the holder of the lock.
func (e *LockedError) Error() string {
	return fmt.Sprintf("%s: %s", workspace.ErrClaimLocked, e.Holder)
}

// Is reports whether the target is workspace.ErrClaimLocked.
func (e *LockedError) Is(target error) bool { return target == workspace.ErrClaimLocked }

// Take makes the claim of the whole workspace of tx for the job of
// req, in the transaction that starts the phase of the job. The caller rolls the
// transaction back on every error, so a refused claim changes nothing.
//
// The second call for the same job and plan returns the first claim: another
// runner took the phase again. It ends a live claim of an older plan of the job, and a
// claim whose lease ended: such a claim holds nothing, and a job that it blocks does
// not start again.
// It returns:
//   - a LockedError, when the workspace has a lock,
//   - a HeldError with the live claim of another holder, whatever addresses
//     that claim names, because this claim takes turns with every claim,
//   - a workspace.TouchedBaseError, when the current state version is not the base. A first
//     state version that came after the plan is such a version,
//   - ErrEncryptionUnknown, when the store does not know whether the client encrypted
//     the current state version. For a state that the client encrypted, the
//     exclusive writer stores its exact bytes and serial.
func Take(ctx context.Context, tx workspace.ClaimTx, req Request) (workspace.Claim, error) {
	if req.JobID == "" || req.At.IsZero() {
		return workspace.Claim{}, fmt.Errorf(
			"%w: a claim of the whole workspace names its job and its time",
			workspace.ErrClaimInvalid,
		)
	}

	if (req.Base == "") != req.NoState {
		return workspace.Claim{}, fmt.Errorf("%w: %w", workspace.ErrClaimInvalid, ErrBase)
	}

	w, err := tx.Workspace(ctx)
	if err != nil {
		return workspace.Claim{}, fmt.Errorf("read the workspace: %w", err)
	}

	if w.Lock.Locked() {
		return workspace.Claim{}, &LockedError{Holder: w.Lock.Holder}
	}

	held, err := heldClaim(ctx, tx, req)
	if err != nil {
		return workspace.Claim{}, err
	}

	current, encryption, err := tx.CurrentVersion(ctx)
	if err != nil {
		return workspace.Claim{}, fmt.Errorf("read the current state version: %w", err)
	}

	// An empty current version and an empty base are the same only when the
	// plan recorded that there is no state, which the check above proves.
	if current != req.Base {
		return workspace.Claim{}, &workspace.TouchedBaseError{Version: current}
	}

	// For a client-encrypted state, the exclusive writer stores its exact
	// bytes and serial. Only a missing record stops the claim until the server reads
	// the stored state and records the answer.
	if !encryption.Known() {
		return workspace.Claim{}, ErrEncryptionUnknown
	}

	if held != nil {
		return *held, nil
	}

	return insert(ctx, tx, &w, req)
}

// heldClaim reads the live claims of the workspace. It returns the claim
// that the job of req already holds for its plan, or nil. It ends another live
// claim of the job, and refuses the claim of each other holder.
func heldClaim(ctx context.Context, tx workspace.ClaimTx, req Request) (*workspace.Claim, error) {
	claims, err := tx.Claims(ctx)
	if err != nil {
		return nil, fmt.Errorf("read claims: %w", err)
	}

	var held *workspace.Claim

	for i := range claims {
		c := &claims[i]

		switch {
		case c.State != workspace.ClaimAccepted:
		case c.LeaseEnded(req.At):
			if err := tx.EndExpired(ctx, c.ID, req.At); err != nil {
				return nil, fmt.Errorf("end the expired claim %s: %w", c.ID, err)
			}
		case c.JobID != req.JobID:
			return nil, &HeldError{Claim: c.ID, Job: c.JobID, Holder: c.Principal}
		case c.HoldsWhole(req.JobID, req.PlanID):
			held = c
		default:
			if err := tx.EndSuperseded(ctx, c.ID, req.PlanID, req.At); err != nil {
				return nil, fmt.Errorf("end the claim %s of the job: %w", c.ID, err)
			}
		}
	}

	return held, nil
}

// insert stores the claim of req on the workspace w with its audit entry.
func insert(ctx context.Context, tx workspace.ClaimTx, w *workspace.Workspace, req Request) (workspace.Claim, error) {
	at := req.At.UTC().Truncate(time.Millisecond)

	claim := workspace.Claim{
		ID: ident.NewID(
			workspace.ClaimIDPrefix,
		),
		WorkspaceID:      w.ID,
		Base:             req.Base,
		NoState:          req.NoState,
		Addresses:        []string{},
		Principal:        history.ServerSubject,
		JobID:            req.JobID,
		Trigger:          "",
		State:            workspace.ClaimAccepted,
		BlockerID:        "",
		OverlapAddress:   "",
		StrictCase:       workspace.StrictWholeWorkspace,
		RefusalCase:      workspace.StrictNone,
		PlanID:           req.PlanID,
		StartedAt:        at,
		EndedAt:          time.Time{},
		LeaseEndsAt:      time.Time{},
		RenewedAt:        time.Time{},
		LastClientSerial: nil,
	}

	entry, err := claimEntry(w, &claim)
	if err != nil {
		return workspace.Claim{}, err
	}

	if err := tx.Insert(ctx, claim, entry); err != nil {
		return workspace.Claim{}, fmt.Errorf("record the claim of the whole workspace: %w", err)
	}

	return claim, nil
}

// claimEntry returns the audit entry of the claim c of the whole workspace
// w: the server subject, the unit, the claim, the job, the plan and the base.
func claimEntry(w *workspace.Workspace, c *workspace.Claim) (audit.Entry, error) {
	unit, err := identity.UnitObject("opentofu", w.Ref.Namespace, w.Ref.Name.String())
	if err != nil {
		return audit.Entry{}, fmt.Errorf("unit of the claim %s: %w", c.ID, err)
	}

	base := audit.Change{Key: "base", Old: nil, New: c.Base.String(), Layer: "", TakesEffect: ""}
	if c.NoState {
		base = audit.Change{Key: "noState", Old: nil, New: "true", Layer: "", TakesEffect: ""}
	}

	return audit.Entry{
		At: c.StartedAt, Namespace: w.Ref.Namespace, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionUnitClaimRegister), Object: unit.String(), Version: "", ValuePath: "",
		ValueCount: nil,
		Changes: []audit.Change{
			{Key: "state", Old: nil, New: string(workspace.ClaimAccepted), Layer: "", TakesEffect: ""},
			{Key: "strictCase", Old: nil, New: string(c.StrictCase), Layer: "", TakesEffect: ""},
			{Key: "planId", Old: nil, New: c.PlanID, Layer: "", TakesEffect: ""},
			base,
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: c.ID, PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: c.JobID,
		Reason: "a runner took the phase of the job that changes the workspace", Origin: nil,
	}, nil
}
