package dustpan

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// gateClock is a settable clock.
type gateClock struct {
	now time.Time
	mu  sync.Mutex
}

func (c *gateClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *gateClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// TestPasskeyFailureGateBudget checks the budget of the failed responses of a
// passkey sign-in: 19 failures leave the source in, the 20th refuses it at
// once with no wait, another source stays in, and the source is in again after
// the window of 15 minutes.
func TestPasskeyFailureGateBudget(t *testing.T) {
	t.Parallel()

	clock := &gateClock{now: time.Date(2026, time.November, 6, 12, 0, 0, 0, time.UTC), mu: sync.Mutex{}}

	gate, err := newPasskeyFailureGate(nil, slog.New(slog.DiscardHandler), clock.Now)
	if err != nil {
		t.Fatalf("gate: %v", err)
	}

	source := "192.0.2.7"

	for i := range passkeyFailureLimit - 1 {
		if _, takeErr := gate.Spend(authgate.WithRequest(t.Context(), source)); takeErr != nil {
			t.Fatalf("failure %d: %v", i+1, takeErr)
		}

		if admitErr := gate.Admit(authgate.WithRequest(t.Context(), source)); admitErr != nil {
			t.Fatalf("admit after %d failures: %v", i+1, admitErr)
		}
	}

	gate.Fail(authgate.WithRequest(t.Context(), source))

	started := time.Now()
	err = gate.Admit(authgate.WithRequest(t.Context(), source))

	if !errors.Is(err, authgate.ErrLimited) || !errors.Is(err, identity.ErrRateLimited) {
		t.Fatalf("admit after %d failures: err = %v, want ErrLimited", passkeyFailureLimit, err)
	}

	if time.Since(started) > time.Second {
		t.Errorf("the refusal waited %v, want no wait", time.Since(started))
	}

	if err := gate.Admit(authgate.WithRequest(t.Context(), "192.0.2.8")); err != nil {
		t.Errorf("another source: %v", err)
	}

	clock.Advance(passkeyFailureWindow - time.Minute)

	if err := gate.Admit(authgate.WithRequest(t.Context(), source)); err == nil {
		t.Error("the source was in again before the window ended")
	}

	clock.Advance(2 * time.Minute)

	if err := gate.Admit(authgate.WithRequest(t.Context(), source)); err != nil {
		t.Errorf("the source after the window: %v", err)
	}
}

// TestPasskeyGatesAdmitANewSourceInAFlood spends the whole budget of more
// sources than a gate tracks. A source that sent nothing gets in at both gates:
// the full table refuses no one, so a flood never stops the sign-in of a
// break-glass account. The last source of the flood is still refused.
func TestPasskeyGatesAdmitANewSourceInAFlood(t *testing.T) {
	t.Parallel()

	clock := &gateClock{now: time.Date(2026, time.November, 6, 12, 0, 0, 0, time.UTC), mu: sync.Mutex{}}
	log := slog.New(slog.DiscardHandler)

	failures, err := newPasskeyFailureGate(nil, log, clock.Now)
	if err != nil {
		t.Fatalf("failure gate: %v", err)
	}

	begins, err := newPasskeyBeginGate(log, clock.Now)
	if err != nil {
		t.Fatalf("begin gate: %v", err)
	}

	for name, gate := range map[string]*authgate.Gate{"failures": failures, "begins": begins} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			last := floodGate(t, gate, authgate.DefaultMaxSources+100)

			slowed, err := gate.Spend(authgate.WithRequest(t.Context(), last))
			if !slowed && !errors.Is(err, authgate.ErrLimited) {
				t.Errorf("source over its budget: slowed = %v, err = %v, want a limit", slowed, err)
			}

			slowed, err = gate.Spend(authgate.WithRequest(t.Context(), "192.0.2.99"))
			if slowed || err != nil {
				t.Errorf("new source after the flood: slowed = %v, err = %v, want no limit", slowed, err)
			}
		})
	}
}

// floodGate spends the whole budget of count sources at gate, and returns the
// last one. It fails the test when the gate refuses the first request of one.
func floodGate(t *testing.T, gate *authgate.Gate, count int) string {
	t.Helper()

	last := ""

	for i := range count {
		last = fmt.Sprintf("10.%d.%d.%d", i>>16, (i>>8)&0xff, i&0xff)
		ctx := authgate.WithRequest(t.Context(), last)

		if err := gate.Admit(ctx); err != nil {
			t.Fatalf("first request of source %d of the flood: %v", i+1, err)
		}

		for range authgate.DefaultBurst {
			gate.Fail(ctx)
		}
	}

	return last
}

// TestSecondFactorStartsHaveTheirOwnGate spends the starts of a passkey as a second
// factor for one address, with the gates that the server gives to the routes. The
// starts of a passkey sign-in from the address keep their budget.
func TestSecondFactorStartsHaveTheirOwnGate(t *testing.T) {
	t.Parallel()

	log := slog.New(slog.DiscardHandler)

	begins, err := newPasskeyBeginGate(log, time.Now)
	if err != nil {
		t.Fatalf("begin gate: %v", err)
	}

	second, err := newSecondFactorBeginGate(log, time.Now)
	if err != nil {
		t.Fatalf("second factor gate: %v", err)
	}

	gates := noSignInGates()
	gates.passkeyBeginGate, gates.secondFactorBeginGate = begins, second

	in := new(serverapi.SignIn)
	if err = setSignInLimiters(gates, nil, in); err != nil {
		t.Fatalf("set the limiters: %v", err)
	}

	ctx := authgate.WithRequest(t.Context(), "192.0.2.1")
	for range passkeyBeginBurst {
		if _, err = in.SecondFactorBeginLimiter.Spend(ctx); err != nil {
			t.Fatalf("start under the budget: %v", err)
		}
	}

	if _, err = in.SecondFactorBeginLimiter.Spend(ctx); !errors.Is(err, authgate.ErrLimited) {
		t.Errorf("start over the budget = %v, want ErrLimited", err)
	}

	if slowed, takeErr := in.PasskeyBeginLimiter.Spend(ctx); slowed || takeErr != nil {
		t.Errorf("start of a passkey sign-in: slowed = %v, err = %v, want no limit", slowed, takeErr)
	}
}
