package gate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// Cause says why no gate decided on a unit. It is a fixed text for each class
// of error, so that a decision record never holds a value of a fact, or the
// text of an error from another part of the server.
type Cause string

// The causes. A unit that the gates decided on has the empty cause.
const (
	// CauseUnitUnread is a failed read of the unit, its collection or its
	// labels.
	CauseUnitUnread Cause = "The server could not read the unit."
	// CauseUnitUnknown is a unit that the server does not know.
	CauseUnitUnknown Cause = "The server does not know the unit."
	// CauseGatesUnread is a failed read of the gates, the approval rules and
	// the path sets.
	CauseGatesUnread Cause = "The server could not read the gates of the change."
	// CausePathSets is a set of path sets that no fact can name, for example two
	// with one ID.
	CausePathSets Cause = "The path sets of the unit are not valid together."
	// CauseNoProducer is a server that has nothing to make the facts with.
	CauseNoProducer Cause = "This server cannot make the facts of the change."
	// CauseProducerFailed is a failure of the part of the server that makes the
	// facts. The log of the server has the error.
	CauseProducerFailed Cause = "The server could not make the facts of the change."
	// CauseDocumentLimit is a fact document above MaxFactDocumentBytes with each
	// set empty.
	CauseDocumentLimit Cause = "The facts of the unit are above the size limit."
	// CauseOther is each other error.
	CauseOther Cause = "The server could not prepare the check of the gates."
	// CauseAnotherUnit is the cause of a unit that stands beside a unit with one
	// of the other causes.
	CauseAnotherUnit Cause = "The check of another unit of the change failed."
)

// eachUnit is the index of a factsError that holds for each unit of the change.
const eachUnit = -1

// factsError is an error before any gate decided. It names the unit by its
// index in the change, or eachUnit, and the cause that the record shows.
type factsError struct {
	unit  int
	cause Cause
	err   error
}

// Error returns the text of the error that stopped the evaluation.
func (e *factsError) Error() string { return e.err.Error() }

// Unwrap returns the error that stopped the evaluation.
func (e *factsError) Unwrap() error { return e.err }

// unitCause returns the cause of a failed read of a unit.
func unitCause(err error) Cause {
	if errors.Is(err, ErrNotFound) {
		return CauseUnitUnknown
	}

	return CauseUnitUnread
}

// documentCause returns the cause of a failed fact document.
func documentCause(err error) Cause {
	if errors.Is(err, ErrLimit) {
		return CauseDocumentLimit
	}

	return CauseOther
}

// refuseWithoutFacts refuses the change c, on which no gate decided because of
// err. It writes a decision record with the result error, which names each unit
// with its cause and holds no fact document, and returns a *RefusalError that
// names the record.
//
// It returns an error that is no *RefusalError when no record exists: the
// context of the call ended, or the store did not take the record. The caller
// refuses the change in each case.
func (s *Service) refuseWithoutFacts(ctx context.Context, c Change, err error) error {
	if ctx.Err() != nil {
		return err
	}

	fault := &factsError{unit: eachUnit, cause: CauseOther, err: err}
	if known, ok := errors.AsType[*factsError](err); ok {
		fault = known
	}

	rec := s.newRecord(c)
	rec.Result = ResultError

	var messages []string

	for i := range c.Units {
		cause := CauseAnotherUnit
		if fault.unit == i || fault.unit == eachUnit {
			cause = fault.cause
			messages = append(messages, fmt.Sprintf("No gate decided on %s. %s", c.Units[i], cause))
		}

		var none Facts

		rec.Units = append(rec.Units, UnitResult{
			Unit: UnitRef{
				Object: c.Units[i],
			},
			UnitID: c.Units[i].UnitID(),
			Facts:  none,
			Digest: "",
			Gates:  []PolicyResult{},
			Cause:  cause,
			Result: ResultError,
		})
	}

	if putErr := s.store.Records().Put(ctx, rec, c.Fence); putErr != nil {
		return fmt.Errorf("%w (and the decision record could not be written: %w)", err, putErr)
	}

	// The refusal and the record never hold the text of the error, so the log is
	// the only place that has it.
	s.log.ErrorContext(ctx, "facts of a change not made",
		slog.String("record", string(rec.ID)), slog.String("cause", string(fault.cause)),
		slog.String("error", cleanText(err.Error())))

	return &RefusalError{Err: factsSentinel(err), Record: rec.ID, Messages: messages, Job: nil}
}

// factsSentinel returns the sentinel of a refusal because of err. It is never
// err itself, so that a caller that prints the refusal shows no text of a store
// or a producer. It keeps a limit apart from an outage, because a retry does not
// help for a limit. It keeps namespace.ErrUnavailable, which tells a caller that
// the database does not answer and that a retry can help.
func factsSentinel(err error) error {
	switch {
	case errors.Is(err, ErrRuleFailed):
		return ErrRuleFailed
	case errors.Is(err, ErrLimit):
		return ErrLimit
	case errors.Is(err, namespace.ErrUnavailable):
		return fmt.Errorf("%w: %w", ErrUnavailable, namespace.ErrUnavailable)
	default:
		return ErrUnavailable
	}
}
