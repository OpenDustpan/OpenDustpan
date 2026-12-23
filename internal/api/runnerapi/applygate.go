package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ApplyClaimGate is the job.ApplyClaimGate over the claim registry. For a job
// of the OpenTofu tool it checks the accepted claim of its workspace and the
// live lease of the phase claim; for a job of the Pulumi tool it needs no
// claim; any other tool is denied.
type ApplyClaimGate struct {
	jobs   JobReader
	ops    OperationReader
	claims *workspace.ClaimRegistry
	now    func() time.Time
}

var _ job.ApplyClaimGate = (*ApplyClaimGate)(nil)

// OperationReader reads the durable operation of a phase claim. Get returns
// durable.ErrNotFound for an unknown operation.
type OperationReader interface {
	Get(ctx context.Context, id durable.ID) (durable.Operation, error)
}

// NewApplyClaimGate returns the gate over jobs, the operations ops and claims,
// on the clock now. A nil registry or a nil operation reader denies every
// OpenTofu apply, so a server without them fails closed. A nil now is
// time.Now.
func NewApplyClaimGate(
	jobs JobReader, ops OperationReader, claims *workspace.ClaimRegistry, now func() time.Time,
) *ApplyClaimGate {
	if now == nil {
		now = time.Now
	}

	return &ApplyClaimGate{jobs: jobs, ops: ops, claims: claims, now: now}
}

// ApplyClaimHeld implements job.ApplyClaimGate.
func (g *ApplyClaimGate) ApplyClaimHeld(ctx context.Context, c job.PhaseClaim) error {
	j, err := g.jobs.Get(ctx, c.Job)
	if err != nil {
		return fmt.Errorf("read job %s: %w", c.Job, err)
	}

	switch tool := j.Spec.Unit.Tool(); tool {
	case "opentofu":
		if g.claims == nil {
			return requiredDenial(errNoClaimRegistry)
		}

		// Defense in depth: the session layer asks the registry for the same claim
		// before the apply starts. This gate does not rely on it, and it denies
		// each answer that is not nil.
		denial := denialOf(g.claims.ApplyClaim(
			ctx, workspace.ID(j.Spec.Unit.UnitID()), string(j.ID), j.NewestPlanID(),
		))
		if denial != nil {
			return denial
		}

		return g.leaseHeld(ctx, c.Claim)
	case "pulumi":
		return nil
	default:
		return requiredDenial(fmt.Errorf("%w: the tool %q", errNoApplyRule, tool))
	}
}

// leaseHeld returns nil when c is the live claim of its operation: the
// operation runs, its claim has the token of c, and the leases of c and of the
// stored claim end after now. The claim of a job in the registry holds no
// lease and stays accepted after the runner loses its lease, so this check
// denies the apply of a stale runner. It denies a missing operation and fails
// closed on a store error.
//
// Defense in depth: the session layer refuses a session whose claim was lost,
// and the durable store refuses a write with a lost claim. This check stays so
// that the gate denies a stale runner without them.
func (g *ApplyClaimGate) leaseHeld(ctx context.Context, c durable.Claim) error {
	if g.ops == nil {
		return requiredDenial(errNoOperations)
	}

	op, err := g.ops.Get(ctx, c.Operation)
	if errors.Is(err, durable.ErrNotFound) {
		return requiredDenial(fmt.Errorf("%w: operation %s does not exist", errLeaseLost, c.Operation))
	}

	if err != nil {
		return fmt.Errorf("read operation %s: %w", c.Operation, err)
	}

	// Defense in depth: this check of the state of the operation stays so that an
	// operation that ended denies the apply. It does not rely on the token check
	// below, on the stored operation claim, or on the durable store.
	if op.State != durable.StateRunning {
		return requiredDenial(fmt.Errorf("%w: operation %s is not running", errLeaseLost, c.Operation))
	}

	// Defense in depth: this check of the token stays so that a takeover by
	// another claim denies the apply. It does not rely on the expiry checks.
	if op.Claim.Token != c.Token {
		return requiredDenial(fmt.Errorf("%w: operation %s", errLeaseLost, c.Operation))
	}

	now := g.now()

	// Defense in depth: this check of the expiry of the phase claim stays so that
	// the phase claim that the caller holds denies the apply when it expired. It
	// does not rely on the stored operation claim or on the token check.
	if !now.Before(c.ExpiresAt) {
		return requiredDenial(fmt.Errorf("%w: operation %s", errLeaseLost, c.Operation))
	}

	// Defense in depth: this check of the stored expiry stays so that a lease that
	// ended in the store denies the apply. It does not rely on the expiry of the
	// phase claim.
	if !now.Before(op.Claim.ExpiresAt) {
		return requiredDenial(fmt.Errorf("%w: operation %s", errLeaseLost, c.Operation))
	}

	return nil
}

// errNoOperations is the cause of the denial of a server with no operation
// reader.
var errNoOperations = errors.New("this server has no operation reader")

// errLeaseLost is the cause of the denial of a runner whose lease ended.
var errLeaseLost = errors.New("the lease of the phase claim ended")

// claimStateNone is the claim state of an apply denial for a job with no claim.
const claimStateNone = "none"

// errNoClaimRegistry is the cause of the denial of a server with no claim
// registry.
var errNoClaimRegistry = errors.New("this server has no claim registry")

// errNoApplyRule is the cause of the denial of a tool with no apply claim rule.
var errNoApplyRule = errors.New("the tool has no apply claim rule")

// requiredDenial returns the denial of an apply with no accepted claim.
func requiredDenial(cause error) error {
	return &job.ApplyDenialError{Code: job.ApplyDenialRequired, ClaimState: claimStateNone, Blocker: "", Err: cause}
}

// denialOf maps the answer of ClaimRegistry.ApplyClaim to the error of the
// gate: nil stays nil, a refusal or a missing claim becomes an
// ApplyDenialError that names the code, the claim state and the blocker, and
// any other error (a store that does not answer) is returned as it is, so that
// the gate never turns it into an allow.
func denialOf(err error) error {
	if err == nil {
		return nil
	}

	if overlap, ok := errors.AsType[*workspace.OverlapError](err); ok {
		return &job.ApplyDenialError{
			Code: job.ApplyDenialOverlap, ClaimState: string(workspace.ClaimRefused),
			Blocker: overlap.Blocker, Err: err,
		}
	}

	if errors.Is(err, workspace.ErrClaimRequired) {
		return requiredDenial(err)
	}

	return err
}
