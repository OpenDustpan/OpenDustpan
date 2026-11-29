package job

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DenialAuditor appends the audit entry of a denial that changes no job.
// audit.Store implements it.
type DenialAuditor interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// The codes of an apply denial, as the audit entry and the runner protocol name
// them.
const (
	// ApplyDenialRequired is the code of an apply with no accepted claim.
	ApplyDenialRequired = "claim-required"
	// ApplyDenialOverlap is the code of an apply of a job whose claim the
	// server refused because it overlaps another claim.
	ApplyDenialOverlap = "claim-overlap"
	// ApplyDenialCheckFailed is the code of an apply that the gate could not
	// check, for example because a store did not answer. The apply is denied.
	ApplyDenialCheckFailed = "claim-check-failed"
)

// ApplyDenialError is the error of an ApplyClaimGate that denies an apply. It
// matches ErrApplyClaimRequired and the error that it wraps. Its fields go
// into the audit entry of the denial.
type ApplyDenialError struct {
	// Code is ApplyDenialRequired or ApplyDenialOverlap.
	Code string
	// ClaimState is the state of the claim of the job: "refused" or "none".
	ClaimState string
	// Blocker is the ID of the blocking claim, or empty.
	Blocker string
	// Err is the cause. It can be nil.
	Err error
}

// Error implements error.
func (e *ApplyDenialError) Error() string {
	if e.Err == nil {
		return ErrApplyClaimRequired.Error() + ": " + e.Code
	}

	return ErrApplyClaimRequired.Error() + ": " + e.Err.Error()
}

// Unwrap returns ErrApplyClaimRequired and the cause.
func (e *ApplyDenialError) Unwrap() []error {
	if e.Err == nil {
		return []error{ErrApplyClaimRequired}
	}

	return []error{ErrApplyClaimRequired, e.Err}
}

// applyGuard is what checkApplyClaim needs: the gate, and what it needs to
// write the audit entry of a denial.
type applyGuard struct {
	gate  ApplyClaimGate
	jobs  Store
	audit DenialAuditor
	now   func() time.Time
	log   *slog.Logger
}

// recordDenial appends the audit entry of the apply denial err of the claim pc,
// with the outcome denied. An err that does not match ErrApplyClaimRequired is
// a gate that could not check the claim: its entry has the code
// ApplyDenialCheckFailed. When the job cannot be read, the entry names the job
// ID and the namespace of the fence of pc. A failure to read the job or to
// append is logged and does not change the denial: the apply stays denied.
//
// Defense in depth: NewRecorder, NewApplyClaimer and UseApplyGate refuse a
// recorder or a claimer with no auditor. This check stays so that a guard that
// a new caller builds writes a warning and not nothing. It does not rely on
// those checks, and the denial stays a denial.
func (g *applyGuard) recordDenial(ctx context.Context, pc PhaseClaim, err error) {
	if g.audit == nil {
		g.log.WarnContext(ctx, "write no audit entry of a denied apply: no denial auditor",
			slog.String("job", string(pc.Job)), slog.String("error", err.Error()))

		return
	}

	ctx, cancel := endContext(ctx)
	defer cancel()

	entry := g.denialEntry(ctx, pc, err)

	if _, appendErr := g.audit.Append(ctx, pc.Fence, entry); appendErr != nil {
		g.log.WarnContext(ctx, "append the audit entry of a denied apply",
			slog.String("job", string(pc.Job)), slog.String("error", appendErr.Error()))
	}
}

// denialEntry returns the audit entry of the apply denial err of the claim pc.
// It names the unit of the job, or the job ID and the namespace of the fence of
// pc when the job cannot be read.
func (g *applyGuard) denialEntry(ctx context.Context, pc PhaseClaim, err error) audit.Entry {
	fields := denialFields(err)
	code, state, blocker := fields.Code, fields.ClaimState, fields.Blocker

	entry := audit.Entry{
		At: g.now().UTC(), Namespace: pc.Fence.Namespace, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(ActionRunnerClaim), Object: string(pc.Job), Version: "", ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			{Key: "code", Old: nil, New: code, Layer: "", TakesEffect: ""},
			{Key: "phase", Old: nil, New: strconv.Itoa(pc.Phase), Layer: "", TakesEffect: ""},
			{Key: "claimState", Old: nil, New: state, Layer: "", TakesEffect: ""},
			{Key: "blockerId", Old: nil, New: blocker, Layer: "", TakesEffect: ""},
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeDenied, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(pc.Job),
		Reason: "apply denied: " + code, Origin: nil,
	}

	// Defense in depth: NewRecorder refuses a nil job store. This check stays so
	// that a guard that a new caller builds still writes the entry, with the
	// job ID and the fence of pc.
	if g.jobs == nil {
		g.log.WarnContext(ctx, "read the job of a denied apply: no job store", slog.String("job", string(pc.Job)))

		return entry
	}

	j, getErr := g.jobs.Get(ctx, pc.Job)
	if getErr != nil {
		g.log.WarnContext(ctx, "read the job of a denied apply",
			slog.String("job", string(pc.Job)), slog.String("error", getErr.Error()))

		return entry
	}

	unit := j.Spec.Unit
	entry.Namespace, entry.Object, entry.ObjectID, entry.JobID = unit.Namespace(), unit.String(), unit.UnitID(),
		string(j.ID)

	return entry
}

// denialNone is the value of a claim state or a blocking claim that a denial
// does not name.
const denialNone = "none"

// denialFields returns the code, the claim state and the blocking claim of the
// apply denial err, in the fields of an ApplyDenialError. An err that does not
// match ErrApplyClaimRequired has the code ApplyDenialCheckFailed and the claim
// state "unknown".
func denialFields(err error) ApplyDenialError {
	if !errors.Is(err, ErrApplyClaimRequired) {
		return ApplyDenialError{Code: ApplyDenialCheckFailed, ClaimState: "unknown", Blocker: denialNone, Err: nil}
	}

	out := ApplyDenialError{Code: ApplyDenialRequired, ClaimState: denialNone, Blocker: denialNone, Err: nil}

	if denial, ok := errors.AsType[*ApplyDenialError](err); ok {
		out.Code = denial.Code

		if denial.ClaimState != "" {
			out.ClaimState = denial.ClaimState
		}

		if denial.Blocker != "" {
			out.Blocker = denial.Blocker
		}
	}

	return out
}
