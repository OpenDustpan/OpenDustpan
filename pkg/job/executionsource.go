package job

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrExecutionRefused reports execution settings that the server cannot use. The error is
// an *ExecutionRefusedError, which has the reason.
var ErrExecutionRefused = errors.New("the execution settings are refused")

// ExecutionReason says why the server cannot use the execution settings of a unit. It is
// the last part of the audit reason and of the error code.
type ExecutionReason string

// The reasons.
const (
	// ExecutionSourceMissing means that the selected source does not exist or has no
	// execution block.
	ExecutionSourceMissing ExecutionReason = "source-missing"
	// ExecutionStoredSteps means that the unit stores custom steps and selects a source.
	ExecutionStoredSteps ExecutionReason = "stored-steps"
	// ExecutionInvalid means that the block of the source is not valid.
	ExecutionInvalid ExecutionReason = "invalid"
	// ExecutionLimit means that the block of the source is above the limit.
	ExecutionLimit ExecutionReason = "limit"
	// ExecutionImageUnsupported means that the block names an image, and no runner of this
	// version starts a container for a phase.
	ExecutionImageUnsupported ExecutionReason = "image-unsupported"
	// ExecutionPlanRevision means that the revision that a job fixed cannot be used any more.
	ExecutionPlanRevision ExecutionReason = "plan-revision"
)

// ReasonPlanRevision is the reason of a job that ended because the revision of its
// execution settings was retracted, or because the profile was deleted.
const ReasonPlanRevision = "the profile revision of the execution settings of this job cannot be used any more: " +
	"start a new job"

// ExecutionRefusedError is the refusal of execution settings. It wraps
// ErrExecutionRefused.
type ExecutionRefusedError struct {
	Reason ExecutionReason
	// Source is the source that the unit selects.
	Source ExecutionSource
	// Version is the revision that the server read, or empty when it read none.
	Version string
	// Detail tells a person what is wrong and what to do. It holds no text of a driver and
	// no hidden character.
	Detail string
}

// Error implements error.
func (e *ExecutionRefusedError) Error() string { return e.Detail }

// Unwrap returns ErrExecutionRefused.
func (e *ExecutionRefusedError) Unwrap() error { return ErrExecutionRefused }

// ResolvedExecution is the answer of an ExecutionResolver.
type ResolvedExecution struct {
	// Steps replace the default steps of the tool. Nil keeps the default steps.
	Steps []Step
	// Execution is the evidence: where the steps and the time limits came from.
	Execution Execution
}

// ExecutionResolver gives the execution settings of one start. The service calls it for
// each start on a runner but a drift check, after it checked the actions of the caller. It
// opens no profile and delivers no credential.
type ExecutionResolver interface {
	// Resolve returns the settings for a job with the unit and the operation of spec. It
	// returns an *ExecutionRefusedError when the source that the unit selects is missing
	// or cannot be used, and never the default of the tool in its place. Any other error
	// means that a store did not answer.
	Resolve(ctx context.Context, spec *Spec) (ResolvedExecution, error)
}

// RevisionCheck tells if a phase can still use the profile revision that its job fixed.
type RevisionCheck interface {
	// Usable returns an *ExecutionRefusedError with ExecutionPlanRevision for a retracted
	// revision, and for a profile or a revision that is deleted or unknown. Any other error
	// means that the store did not answer.
	Usable(ctx context.Context, ns namespace.Name, profileID string, revision int) error
}

// Replayer finds the job that an earlier start with the same idempotency key made. Each
// SQL store adapter implements it beside Store.
type Replayer interface {
	// Replay returns the job that the key of j names, with the rules of Store.Create: false
	// for a job with no key, for a key that names no job and for an expired key, and
	// ErrKeyConflict for a key that names the job of another request. It writes nothing.
	Replay(ctx context.Context, j *Job) (Job, bool, error)
}

// resolveExecution sets the steps and the evidence of the execution settings in spec. A
// write-back job has no steps, and a drift check keeps its fixed steps, so neither has
// settings.
func (s *service) resolveExecution(ctx context.Context, spec *Spec) error {
	if s.execution == nil || spec.Executor != ExecutorRunner || spec.Purpose == PurposeDriftCheck {
		return nil
	}

	got, err := s.execution.Resolve(ctx, spec)
	if err != nil {
		return fmt.Errorf("execution settings: %w", err)
	}

	if len(got.Steps) > 0 {
		// Defense in depth: the resolver takes the steps from a checked block. This check stays
		// so that a new resolver cannot start steps that no rule saw. It relies on neither the
		// block nor the check of the runner.
		if err := ValidateSteps(got.Steps); err != nil {
			return fmt.Errorf("steps of the execution settings: %w", err)
		}

		spec.Steps = got.Steps
	}

	*spec = spec.WithExecution(got.Execution)

	return nil
}

// refusedStart is a start whose execution settings the server refused.
type refusedStart struct {
	actor  Actor
	source SourceKind
	req    *StartRequest
	spec   *Spec
}

// refuseExecution answers err, the error of resolveExecution. When the idempotency key of
// the request names the job of the same request, the answer is that job: the profile can change
// or go away between a start and its retry, and the retry must not fail for it. The caller
// passed the actions of spec, and Replay gives a job only when it has the unit and the
// executor of spec. Otherwise a refusal writes its denied entry.
func (s *service) refuseExecution(
	ctx context.Context, start refusedStart, err error,
) (Job, bool, error) {
	req, spec := start.req, start.spec

	refused, ok := errors.AsType[*ExecutionRefusedError](err)
	if !ok {
		return Job{}, false, err
	}

	if replayer, has := s.store.(Replayer); has && req.IdempotencyKey != "" {
		var probe Job

		probe.Spec = *spec
		probe.IdempotencyKey = scopedKey(start.actor.Principal.Subject, req.IdempotencyKey)
		probe.RequestHash = requestHash(start.source, req)

		first, found, replayErr := replayer.Replay(ctx, &probe)
		if replayErr != nil {
			return Job{}, false, fmt.Errorf("retry of a start: %w", replayErr)
		}

		if found {
			return first, false, nil
		}
	}

	err = startRefusal(spec, err)

	target, ok := errors.AsType[*StartRefusalError](err)
	if !ok {
		return Job{}, false, err
	}

	fence, fenceErr := s.fences.Fence(ctx, spec.Unit.Namespace())
	if fenceErr != nil {
		return Job{}, false, fmt.Errorf("%w; the denial entry is not written: fence of %s: %w", err,
			spec.Unit.Namespace(), fenceErr)
	}

	e := s.refusedEntry(start.actor, req, target.Action, target.Object)
	e.Version = refused.Version

	return Job{}, false, s.writeDenial(ctx, fence, e, executionAuditReason(refused), err)
}

// executionAuditReason returns the audit reason of a refusal: the source and the reason.
func executionAuditReason(e *ExecutionRefusedError) string {
	return "execution settings from " + string(e.Source) + ": " + string(e.Reason)
}

// checkRevisions returns the refusal of check for the profile revisions that the execution
// settings of j fixed. A nil check refuses a job that fixed one.
func checkRevisions(ctx context.Context, check RevisionCheck, j *Job) error {
	x := j.Spec.Execution()

	for _, o := range []Origin{x.StepsOrigin(), x.TimeoutsOrigin()} {
		if o.Source != SourceProfile {
			continue
		}

		if check == nil {
			return &ExecutionRefusedError{
				Reason: ExecutionPlanRevision, Source: o.Source, Version: "", Detail: ReasonPlanRevision,
			}
		}

		if err := check.Usable(ctx, j.Spec.Unit.Namespace(), o.ProfileID, o.Revision); err != nil {
			return fmt.Errorf("profile revision of the job: %w", err)
		}
	}

	return nil
}
