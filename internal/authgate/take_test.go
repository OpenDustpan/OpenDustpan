package authgate_test

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// takeConfig returns a budget of three units that gives none back during a
// test.
func takeConfig() authgate.Config {
	return authgate.Config{
		Next: noTokens{}, Charge: nil, Logger: nil, Now: nil, Failures: nil, Window: 0, CounterErrors: nil,
		Scope: "", Burst: 3, Refill: time.Hour, Penalty: time.Second, MaxWaiting: math.MaxInt, MaxSources: 0,
	}
}

type noTokens struct{}

func (noTokens) AuthenticateToken(context.Context, string) (identity.Principal, error) {
	var none identity.Principal

	return none, identity.ErrUnauthenticated
}

// TestSpendIsOneStep sends many requests at the same time. No more than the
// budget pass, and another source keeps its own budget.
func TestSpendIsOneStep(t *testing.T) {
	t.Parallel()

	g, err := authgate.NewRefusing(takeConfig())
	if err != nil {
		t.Fatalf("gate: %v", err)
	}

	var (
		passed atomic.Int64
		done   sync.WaitGroup
	)

	for range 200 {
		done.Go(func() {
			slowed, err := g.Spend(authgate.WithRequest(t.Context(), "192.0.2.1"))
			if err == nil {
				passed.Add(1)
			} else if !errors.Is(err, authgate.ErrLimited) {
				t.Errorf("take = %v, want the limit", err)
			}

			if slowed {
				t.Error("a refusing gate slowed a request")
			}
		})
	}

	done.Wait()

	if n := passed.Load(); n != 3 {
		t.Fatalf("%d requests passed, want 3", n)
	}

	if _, err := g.Spend(authgate.WithRequest(t.Context(), "192.0.2.2")); err != nil {
		t.Fatalf("another source: %v", err)
	}
}

// countSlowed takes a unit of one source, and adds 1 to slowed when the gate
// slowed the request. A refusal fails the test.
func countSlowed(t *testing.T, g *authgate.Gate, slowed *atomic.Int64) {
	t.Helper()

	late, err := g.Spend(authgate.WithRequest(t.Context(), "192.0.2.1"))
	if err != nil {
		t.Errorf("take: %v", err)
	}

	if late {
		slowed.Add(1)
	}
}

// TestSpendSlowsAndNeverRefuses sends 1,000 requests of one source to a gate that
// waits. Each one passes, and none waits longer than one penalty.
func TestSpendSlowsAndNeverRefuses(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		g, err := authgate.New(takeConfig())
		if err != nil {
			t.Fatalf("gate: %v", err)
		}

		var (
			slowed atomic.Int64
			done   sync.WaitGroup
		)

		early, late := time.AfterFunc(time.Second-1, func() {}), time.AfterFunc(time.Second+1, func() {})

		for range 1000 {
			done.Go(func() {
				countSlowed(t, g, &slowed)
			})
		}

		done.Wait()

		if n := slowed.Load(); n != 997 {
			t.Fatalf("%d requests were slowed, want 997", n)
		}

		// Stop reports false for a timer that fired.
		if early.Stop() || !late.Stop() {
			t.Fatal("the slowed requests did not wait 1s")
		}
	})
}

// TestSpendWithNoSource takes units for requests with no source in the context.
// They share one budget and are never free of the limit.
func TestSpendWithNoSource(t *testing.T) {
	t.Parallel()

	g, err := authgate.NewRefusing(takeConfig())
	if err != nil {
		t.Fatalf("gate: %v", err)
	}

	for n := range 3 {
		if _, err := g.Spend(t.Context()); err != nil {
			t.Fatalf("take %d: %v", n, err)
		}
	}

	if _, err := g.Spend(t.Context()); !errors.Is(err, authgate.ErrLimited) {
		t.Fatalf("take over the budget = %v, want ErrLimited", err)
	}
}
