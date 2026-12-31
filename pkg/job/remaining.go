package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrStateNotCountable reports that the server cannot count the resources in the
// current state of a unit, and that a second try gives the same answer. The client
// encrypted the state, the state is damaged, or the unit does not exist now.
var ErrStateNotCountable = errors.New("the server cannot count the resources of the state")

// EncryptedStateError is the ErrStateNotCountable of a state that the client encrypted.
// Only for this error does the server use the count of the runner, which has the key.
type EncryptedStateError struct {
	// State is the name of the current state. The runner must have counted this state.
	// It is empty when the server cannot name the state.
	State string
}

// Error implements error.
func (e *EncryptedStateError) Error() string {
	return ErrStateNotCountable.Error() + ": the client encrypted the state"
}

// Unwrap returns ErrStateNotCountable.
func (e *EncryptedStateError) Unwrap() error { return ErrStateNotCountable }

// ResourceCount is the number of managed resources that an executor counted in a state.
type ResourceCount struct {
	Resources int64
	// State is the name of the state that the executor counted, in the form of the tool.
	State string
}

// ErrCreateNotFinished reports a state that holds no resource and that records a create
// that did not finish. The resource of that create can exist, and a second destroy does
// not change the answer.
var ErrCreateNotFinished = errors.New("the state records a create that did not finish")

// ReasonCreateNotFinished is the reason of a destroy job whose steps succeeded, when the
// state records a create that did not finish.
const ReasonCreateNotFinished = "the server cannot confirm the destroy: the state records a create that did not finish"

// ReasonDestroyNotConfirmed is the reason of a destroy job whose steps succeeded, when
// the server cannot count the resources that are left.
const ReasonDestroyNotConfirmed = "the server cannot confirm the destroy: it cannot count the resources in the state"

// ReasonRunnerCountedNone is the reason of a destroy job that succeeded with the count of
// the runner, because the client encrypted the state.
const ReasonRunnerCountedNone = "the runner counted 0 resources in the state, because the client encrypted it"

// ReasonRunnerCountedOther is the reason of a destroy job whose steps succeeded, when the
// client encrypted the state and the runner counted a state that is not the current one.
// The configuration of the job then does not use the state of its unit.
const ReasonRunnerCountedOther = "the server cannot confirm the destroy: the runner counted another state, " +
	"not the current state"

// remainingResources counts the managed resources in the current state of a unit. The
// claimer asks it at the end of a destroy.
type remainingResources interface {
	// Remaining returns the number of managed resources in the current state of unit,
	// which carries its stable unit ID. A unit with no state has 0. It returns
	// ErrStateNotCountable when no later call can count them, *EncryptedStateError when the
	// reason is that the client encrypted the state, ErrCreateNotFinished when
	// no resource is left and a create did not finish, and its store errors wrapped.
	Remaining(ctx context.Context, unit identity.Object) (int64, error)
}

// UseRemainingResources gives c the count of the resources that a destroy left, for a
// claimer that a caller built before the count exists. It returns ErrInvalid, and
// leaves c as it was, for a nil count. A claimer that no caller gave a count ends each
// destroy job failed with ReasonDestroyNotConfirmed.
func (c *DurableClaimer) UseRemainingResources(r remainingResources) error {
	if r == nil {
		return fmt.Errorf("%w: no count of the remaining resources", ErrInvalid)
	}

	c.remaining = r

	return nil
}

// provenOutcome checks the outcome o of the phase of pc against its step records, and
// returns the outcome that the server can prove. See checkOutcome and destroyOutcome.
func (c *DurableClaimer) provenOutcome(ctx context.Context, j *Job, pc *PhaseClaim, o Outcome) (Outcome, error) {
	if err := c.checkOutcome(ctx, j, pc, o); err != nil {
		return Outcome{LeaseLost: false, Succeeded: false, Message: "", ResourcesLeft: nil, UnstoredState: nil}, err
	}

	// The job shows the message of a success, so only the server writes one.
	if o.Succeeded {
		o.Message = ""
	}

	return c.destroyOutcome(ctx, j, pc.Phase, o)
}

// destroyOutcome returns the outcome of the phase of j that succeeded with o by its step
// records. The end of a destroy also needs a state with no managed resource. When
// resources are left, or nobody can count them, the phase failed. An error means that
// the caller can send the end again.
func (c *DurableClaimer) destroyOutcome(ctx context.Context, j *Job, phase int, o Outcome) (Outcome, error) {
	if !o.Succeeded || j.Spec.Operation != OperationDestroy || j.Phases[phase].Kind != PhaseApply {
		return o, nil
	}

	// Defense in depth: a server with a missing wire must not end a destroy with a
	// success. The start of the server refuses a missing count too.
	if c.remaining == nil {
		return Outcome{
			LeaseLost:     false,
			Succeeded:     false,
			Message:       ReasonDestroyNotConfirmed,
			ResourcesLeft: nil,
			UnstoredState: nil,
		}, nil
	}

	n, err := c.remaining.Remaining(ctx, j.Spec.Unit)

	if encrypted, ok := errors.AsType[*EncryptedStateError](err); ok {
		return runnerCount(o.ResourcesLeft, encrypted.State), nil
	}

	switch {
	case errors.Is(err, ErrStateNotCountable):
		c.log.WarnContext(ctx, "the server cannot count the resources that a destroy left",
			slog.String("job", string(j.ID)), slog.Any("error", err))

		return Outcome{
			LeaseLost:     false,
			Succeeded:     false,
			Message:       ReasonDestroyNotConfirmed,
			ResourcesLeft: nil,
			UnstoredState: nil,
		}, nil
	case errors.Is(err, ErrCreateNotFinished):
		return Outcome{
			LeaseLost:     false,
			Succeeded:     false,
			Message:       ReasonCreateNotFinished,
			ResourcesLeft: nil,
			UnstoredState: nil,
		}, nil
	case err != nil:
		return Outcome{
			LeaseLost: false, Succeeded: false,
			Message: "", ResourcesLeft: nil,
			UnstoredState: nil,
		}, fmt.Errorf(
			"count the resources that the destroy of job %s left: %w",
			j.ID,
			err,
		)
	case n < 0:
		// Defense in depth: a count below 0 is a fault of the adapter and no proof.
		return Outcome{
			LeaseLost:     false,
			Succeeded:     false,
			Message:       ReasonDestroyNotConfirmed,
			ResourcesLeft: nil,
			UnstoredState: nil,
		}, nil
	case n > 0:
		return Outcome{
			LeaseLost: false, Succeeded: false,
			Message:       "the destroy left " + resources(n) + " in the state",
			ResourcesLeft: nil,
			UnstoredState: nil,
		}, nil
	default:
		return o, nil
	}
}

// runnerCount returns the outcome of a destroy whose state the client encrypted, from
// the count left of the runner and the name current of the current state. A missing
// count, a count below 0 and a count of another state are no proof.
func runnerCount(left *ResourceCount, current string) Outcome {
	switch {
	case left == nil, current == "", left.Resources < 0:
		return Outcome{
			LeaseLost:     false,
			Succeeded:     false,
			Message:       ReasonDestroyNotConfirmed,
			ResourcesLeft: nil,
			UnstoredState: nil,
		}
	case left.State != current:
		return Outcome{
			LeaseLost:     false,
			Succeeded:     false,
			Message:       ReasonRunnerCountedOther,
			ResourcesLeft: nil,
			UnstoredState: nil,
		}
	case left.Resources > 0:
		return Outcome{
			LeaseLost: false, Succeeded: false,
			Message: "the destroy left " + resources(left.Resources) +
				" in the state. The runner counted, because the client encrypted the state",
			ResourcesLeft: nil,
			UnstoredState: nil,
		}
	default:
		return Outcome{
			LeaseLost:     false,
			Succeeded:     true,
			Message:       ReasonRunnerCountedNone,
			ResourcesLeft: nil,
			UnstoredState: nil,
		}
	}
}

// resources returns the number n with its noun.
func resources(n int64) string {
	if n == 1 {
		return "1 resource"
	}

	return fmt.Sprintf("%d resources", n)
}
