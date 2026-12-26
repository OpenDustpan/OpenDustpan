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

// remainingResources counts the managed resources in the current state of a unit. The
// claimer asks it at the end of a destroy.
type remainingResources interface {
	// Remaining returns the number of managed resources in the current state of unit,
	// which carries its stable unit ID. A unit with no state has 0. It returns
	// ErrStateNotCountable when no later call can count them, ErrCreateNotFinished when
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
		return Outcome{Succeeded: false, Message: ""}, err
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
		return Outcome{Succeeded: false, Message: ReasonDestroyNotConfirmed}, nil
	}

	n, err := c.remaining.Remaining(ctx, j.Spec.Unit)

	switch {
	case errors.Is(err, ErrStateNotCountable):
		c.log.WarnContext(ctx, "the server cannot count the resources that a destroy left",
			slog.String("job", string(j.ID)), slog.Any("error", err))

		return Outcome{Succeeded: false, Message: ReasonDestroyNotConfirmed}, nil
	case errors.Is(err, ErrCreateNotFinished):
		return Outcome{Succeeded: false, Message: ReasonCreateNotFinished}, nil
	case err != nil:
		return Outcome{
			Succeeded: false,
			Message:   "",
		}, fmt.Errorf(
			"count the resources that the destroy of job %s left: %w",
			j.ID,
			err,
		)
	case n < 0:
		// Defense in depth: a count below 0 is a fault of the adapter and no proof.
		return Outcome{Succeeded: false, Message: ReasonDestroyNotConfirmed}, nil
	case n == 1:
		return Outcome{Succeeded: false, Message: "the destroy left 1 resource in the state"}, nil
	case n > 0:
		return Outcome{Succeeded: false, Message: fmt.Sprintf("the destroy left %d resources in the state", n)}, nil
	default:
		return o, nil
	}
}
