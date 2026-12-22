package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestTokenFreshCheck sends hostile contexts to the check of the fresh step
// guard of the access token service: each one is refused with a denial.
func TestTokenFreshCheck(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 23, 12, 0, 0, 0, time.UTC)
	check := tokenFreshCheck(nil, func() time.Time { return now }, slog.New(slog.DiscardHandler))

	signedIn := func(at time.Time) func(context.Context) context.Context {
		return func(ctx context.Context) context.Context {
			return sessionauth.WithSignIn(sessionauth.WithSession(ctx), sessionauth.SignIn{At: at, Provider: "test"})
		}
	}

	cases := []struct {
		with   func(context.Context) context.Context
		name   string
		refuse bool
	}{
		{name: "no session", with: func(ctx context.Context) context.Context { return ctx }, refuse: true},
		{name: "session with no sign-in", with: sessionauth.WithSession, refuse: true},
		{
			name: "sign-in with no session", refuse: true,
			with: func(ctx context.Context) context.Context {
				return sessionauth.WithSignIn(ctx, sessionauth.SignIn{At: now, Provider: "test"})
			},
		},
		{name: "old sign-in", with: signedIn(now.Add(-session.DefaultFreshAuth - time.Second)), refuse: true},
		{name: "sign-in after now", with: signedIn(now.Add(time.Minute)), refuse: true},
		{name: "fresh sign-in", with: signedIn(now.Add(-time.Second)), refuse: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := check(tc.with(t.Context()), "alice")
			if !tc.refuse {
				if err != nil {
					t.Fatalf("check: %v, want nil", err)
				}

				return
			}

			if !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("check: err = %v, want identity.ErrDenied", err)
			}
		})
	}
}

// errOldPassword is the refusal of a step check: the sign-in is recent, and its
// kind does not count.
var errOldPassword = errors.New("a password does not count for a person with a passkey")

// TestGateFreshCheck proves that a change of the gate configuration needs a
// recent sign-in and a step check that passes. A recent sign-in alone is no fresh
// step.
func TestGateFreshCheck(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 23, 12, 0, 0, 0, time.UTC)
	check := gateFreshCheck(tokenFreshCheck(nil, func() time.Time { return now }, slog.New(slog.DiscardHandler)))

	signedIn := func(ctx context.Context, at time.Time) context.Context {
		return sessionauth.WithSignIn(sessionauth.WithSession(ctx), sessionauth.SignIn{At: at, Provider: "test"})
	}
	passed := func() error { return nil }
	refused := func() error { return errOldPassword }

	for name, tt := range map[string]struct {
		with   func(ctx context.Context) context.Context
		want   error
		passes bool
	}{
		"recent sign-in and no step check": {func(ctx context.Context) context.Context {
			return signedIn(ctx, now)
		}, sessionauth.ErrNoStepCheck, false},
		"recent sign-in and a nil check": {func(ctx context.Context) context.Context {
			return sessionauth.WithStepCheck(signedIn(ctx, now), nil)
		}, sessionauth.ErrNoStepCheck, false},
		"recent sign-in of a kind that does not count": {func(ctx context.Context) context.Context {
			return sessionauth.WithStepCheck(signedIn(ctx, now), refused)
		}, errOldPassword, false},
		"step check and an old sign-in": {func(ctx context.Context) context.Context {
			return sessionauth.WithStepCheck(signedIn(ctx, now.Add(-24*time.Hour)), passed)
		}, errTokenFreshStep, false},
		"step check and no session": {func(ctx context.Context) context.Context {
			return sessionauth.WithStepCheck(ctx, passed)
		}, errTokenFreshStep, false},
		"recent fresh step": {func(ctx context.Context) context.Context {
			return sessionauth.WithStepCheck(signedIn(ctx, now), passed)
		}, nil, true},
	} {
		err := check(tt.with(t.Context()), "")
		if (err == nil) != tt.passes || !errors.Is(err, tt.want) {
			t.Errorf("%s: check() = %v, want %v", name, err, tt.want)
		}

		if err != nil && !errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s: check() = %v, want identity.ErrDenied", name, err)
		}
	}
}
