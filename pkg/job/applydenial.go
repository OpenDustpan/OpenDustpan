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
// with the outcome denied. A failure to read the job or to append is logged
// and does not change the denial: the apply stays denied.
func (g *applyGuard) recordDenial(ctx context.Context, pc PhaseClaim, err error) {
	if g.audit == nil || g.jobs == nil {
		return
	}

	ctx, cancel := endContext(ctx)
	defer cancel()

	j, getErr := g.jobs.Get(ctx, pc.Job)
	if getErr != nil {
		g.log.WarnContext(ctx, "read the job of a denied apply",
			slog.String("job", string(pc.Job)), slog.String("error", getErr.Error()))

		return
	}

	code, state, blocker := ApplyDenialRequired, "none", "none"

	if denial, ok := errors.AsType[*ApplyDenialError](err); ok {
		code = denial.Code

		if denial.ClaimState != "" {
			state = denial.ClaimState
		}

		if denial.Blocker != "" {
			blocker = denial.Blocker
		}
	}

	unit := j.Spec.Unit

	entry := audit.Entry{
		At: g.now().UTC(), Namespace: unit.Namespace(), Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(ActionRunnerClaim), Object: unit.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			{Key: "code", Old: nil, New: code, Layer: "", TakesEffect: ""},
			{Key: "phase", Old: nil, New: strconv.Itoa(pc.Phase), Layer: "", TakesEffect: ""},
			{Key: "claimState", Old: nil, New: state, Layer: "", TakesEffect: ""},
			{Key: "blockerId", Old: nil, New: blocker, Layer: "", TakesEffect: ""},
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeDenied, RequestID: "", ObjectID: unit.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(j.ID),
		Reason: "apply denied: " + code, Origin: nil,
	}

	if _, appendErr := g.audit.Append(ctx, pc.Fence, entry); appendErr != nil {
		g.log.WarnContext(ctx, "append the audit entry of a denied apply",
			slog.String("job", string(pc.Job)), slog.String("error", appendErr.Error()))
	}
}
