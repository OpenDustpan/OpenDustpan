package job

import (
	"context"
	"errors"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/identity"
)

// followsClasses are the refusals that the caller of an automatic start can tell
// apart from an outage: the server answered, and the answer is no. The first match
// decides.
func followsClasses() []error {
	return []error{
		ErrKeyConflict,
		ErrPoolRequired,
		ErrUnsupported,
		ErrFrozen,
		ErrFreezeDamaged,
		ErrTooManyFreezes,
		ErrLocked,
		ErrPolicyDenied,
		ErrGateEnforced,
		ErrAgentDenied,
		ErrLimit,
		ErrUnitBusy,
		ErrUnitGone,
		ErrInvalid,
	}
}

// followsError returns the error of a start for its caller. A start that a caller
// made keeps err. An automatic start gets a new error with the class of err and a
// text that the server makes, because err can hold text of a driver, of a policy or
// of a Git host. Only the log gets that text. Each error of startPlan goes through
// this function, so a new step of a start cannot skip it.
//
// The result keeps the action and the unit of a *StartRefusalError, and the mark of a
// *DenialRecordedError, so that the caller writes exactly one denial entry.
func (s *service) followsError(ctx context.Context, f *followsAdmission, err error) error {
	if f == nil || err == nil {
		return err
	}

	if stop, ok := errors.AsType[*deliveryStopError](err); ok {
		return stop.cause
	}
	out := s.followsClass(ctx, f, err)

	if e, ok := errors.AsType[*StartRefusalError](err); ok {
		out = &StartRefusalError{Action: e.Action, Object: e.Object, Err: out}
	}

	if _, ok := errors.AsType[*DenialRecordedError](err); ok {
		out = &DenialRecordedError{Err: out}
	}

	return out
}

// followsClass returns the class of err with a fixed text, and logs err. An error with
// no class is an outage, and so is a check that did not answer: a caller that retries
// must not take one for a final refusal.
func (s *service) followsClass(ctx context.Context, f *followsAdmission, err error) error {
	switch {
	case errors.Is(err, identity.ErrDenied), errors.Is(err, context.Canceled):
		return s.followsRefusal(ctx, f, err)
	case errors.Is(err, errFollowsUnavailable):
		// The check that failed logged its cause.
		return followsOutage(err)
	}

	attrs := []any{slog.String("trigger", f.Expected.Trigger.ID), slog.String("error", err.Error())}

	if class := followsRefused(err); class != nil {
		s.log.WarnContext(ctx, "refuse an automatic start", attrs...)

		return class
	}

	s.log.ErrorContext(ctx, "start a job for a trigger", attrs...)

	return followsOutage(err)
}

// followsOutage returns the fixed error of the outage err. It keeps the match of
// ErrCheckUnavailable, so that a caller that retries sees a check that did not run.
func followsOutage(err error) error {
	if errors.Is(err, ErrCheckUnavailable) {
		return unavailableRefusalError{refusal: errFollowsUnavailable}
	}

	return errFollowsUnavailable
}

// followsRefused returns the refusal that err holds, and nil for an outage.
func followsRefused(err error) error {
	if errors.Is(err, ErrCheckUnavailable) {
		return nil
	}

	if e := followsDetail(err); e != nil {
		return e
	}

	for _, class := range followsClasses() {
		if errors.Is(err, class) {
			return class
		}
	}

	return nil
}

// followsDetail returns the part of err that has only fields of the server, for
// example the wait of a limit or the ID of a freeze, and nil when err has none.
func followsDetail(err error) error {
	if e, ok := errors.AsType[*ExecutionRefusedError](err); ok {
		return e
	}

	if e, ok := errors.AsType[*RefNotFoundError](err); ok {
		return e
	}

	if e, ok := errors.AsType[*SourceUnavailableError](err); ok {
		return e
	}

	if e, ok := errors.AsType[*SourceLimitError](err); ok {
		return e
	}

	if e, ok := errors.AsType[*FrozenError](err); ok {
		return e
	}

	if e, ok := errors.AsType[*BusyError](err); ok {
		return e
	}

	if e, ok := errors.AsType[*GateError](err); ok {
		return e
	}

	return nil
}
