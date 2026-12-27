package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/freshstep"
)

// errNoFreshStep is the refusal of the guard of noFreshStepGuard.
var errNoFreshStep = errors.New("the test gives no fresh step")

// noFreshStepGuard returns the fresh step guard of the setting
// freshAuthEnabled off: it asks for no step.
func noFreshStepGuard(tb testing.TB) freshstep.Guard {
	tb.Helper()

	g, err := freshstep.NewGuard(freshstep.PolicyFunc(func(context.Context) bool { return false }),
		func(context.Context, string) error { return errNoFreshStep })
	if err != nil {
		tb.Fatalf("fresh step guard: %v", err)
	}

	return g
}

// sessionStepGuard returns the fresh step guard of the setting freshAuthEnabled
// on. Like the guard of the server, it reads the sign-in of the console session
// from the context, so a route that does not put it there is refused. The
// guard compares the time of the sign-in with now.
func sessionStepGuard(tb testing.TB, now func() time.Time) freshstep.Guard {
	tb.Helper()

	g, err := freshstep.NewGuard(freshstep.PolicyFunc(func(context.Context) bool { return true }),
		func(ctx context.Context, _ string) error {
			in, ok := sessionauth.SignInFrom(ctx)
			if !ok || !sessionauth.FromSession(ctx) || !sessionauth.Fresh(now(), in.At, time.Hour) {
				return errNoFreshStep
			}

			return nil
		})
	if err != nil {
		tb.Fatalf("fresh step guard: %v", err)
	}

	return g
}
