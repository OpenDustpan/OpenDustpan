package expr

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
)

// wantUnfinished fails the test when err is not the answer for an expression
// that did not finish, or when err blames the expression.
func wantUnfinished(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, profile.ErrUnfinished) || errors.Is(err, profile.ErrReference) {
		t.Fatalf("Eval() error = %v, want only ErrUnfinished", err)
	}
}

// TestEvalEndsAtItsOwnLimit checks the time limit of Eval alone: the context
// of the caller has no deadline, and the expression is correct.
func TestEvalEndsAtItsOwnLimit(t *testing.T) {
	t.Parallel()

	e := mustNew(t, NewLimiter())
	e.timeout = time.Nanosecond

	_, err := e.Eval(t.Context(), `values.n`, map[string]any{"n": 3})
	wantUnfinished(t, err)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Eval() error = %v, want the end of the time limit", err)
	}
}

// TestEvalWithNoFreeRun checks an expression that finds each slot in use.
func TestEvalWithNoFreeRun(t *testing.T) {
	t.Parallel()

	limiter := NewLimiter()
	for range cap(limiter.slots) {
		limiter.slots <- struct{}{}
	}

	// The limit of one minute cannot end the call first.
	e, err := NewWithTimeout(limiter, time.Minute)
	if err != nil {
		t.Fatalf("NewWithTimeout() = %v", err)
	}

	_, err = e.Eval(t.Context(), `values.n`, map[string]any{"n": 3})
	wantUnfinished(t, err)

	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Eval() error = %v, want the refusal of the limiter", err)
	}
}
