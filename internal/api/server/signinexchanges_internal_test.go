package server

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// pendingOf returns a sign-in request with the number n of the provider id that
// started at the time at.
func pendingOf(id string, n uint64, at time.Time) *session.PendingRedirect {
	p := new(session.PendingRedirect)
	p.ProviderID, p.StartedAt = id, at
	binary.BigEndian.PutUint64(p.StateDigest[:], n+1)

	return p
}

// TestAStateGivesOneTokenRequest proves that a state works once, also after its
// token request ended, and that its entry goes when the request expires.
func TestAStateGivesOneTokenRequest(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_800_000_000_000)
	e := newExchanges()

	if _, err := e.begin(nil, now); !errors.Is(err, session.ErrRequestBinding) {
		t.Fatalf("callback with no request = %v, want ErrRequestBinding", err)
	}

	end, err := e.begin(pendingOf("corp", 1, now), now)
	if err != nil {
		t.Fatalf("first use: %v", err)
	}

	end()

	last := now.Add(session.RequestLifetime - time.Nanosecond)
	if _, err := e.begin(pendingOf("corp", 1, now), last); !errors.Is(err, session.ErrReplay) {
		t.Fatalf("second use = %v, want ErrReplay", err)
	}

	if _, err := e.begin(pendingOf("corp", 2, last), last); err != nil {
		t.Fatalf("use of another state: %v", err)
	}

	e.forget(now.Add(session.RequestLifetime))

	if len(e.used) != 1 || len(e.order) != 1 {
		t.Fatalf("%d states and %d entries after the first one ended, want 1 and 1", len(e.used), len(e.order))
	}
}

// TestAProviderGetsALimitedNumberOfTokenRequests proves that the requests to one
// provider at once are bounded, that the bound does not touch another provider,
// and that a refused state is not used.
func TestAProviderGetsALimitedNumberOfTokenRequests(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_800_000_000_000)
	e := newExchanges()

	var end func()

	for n := range uint64(maxExchanges) {
		var err error
		if end, err = e.begin(pendingOf("corp", n, now), now); err != nil {
			t.Fatalf("token request %d: %v", n, err)
		}
	}

	over := pendingOf("corp", maxExchanges, now)
	if _, err := e.begin(over, now); !errors.Is(err, session.ErrMethodUnavailable) {
		t.Fatalf("token request over the limit = %v, want ErrMethodUnavailable", err)
	}

	if _, err := e.begin(pendingOf("partner", maxExchanges+1, now), now); err != nil {
		t.Fatalf("token request to another provider: %v", err)
	}

	end()

	if _, err := e.begin(over, now); err != nil {
		t.Fatalf("token request after one ended: %v", err)
	}
}

// TestUsedStatesAreBounded proves that the memory of the used states does not
// grow without limit.
func TestUsedStatesAreBounded(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_800_000_000_000)
	e := newExchanges()

	for n := range uint64(maxUsedStates + 5) {
		end, err := e.begin(pendingOf("corp", n, now), now)
		if err != nil {
			t.Fatalf("token request %d: %v", n, err)
		}

		end()
	}

	if len(e.used) != maxUsedStates || len(e.order) != maxUsedStates {
		t.Fatalf("%d states and %d entries, want %d", len(e.used), len(e.order), maxUsedStates)
	}
}

// errStubMethod is the failure of failingMethod.
var errStubMethod = errors.New("the method failed")

// failingMethod is a redirect method that refuses each callback.
type failingMethod struct {
	session.RedirectMethod
}

// Finish returns errStubMethod.
func (failingMethod) Finish(context.Context, session.Callback) (session.Assertion, error) {
	var none session.Assertion

	return none, errStubMethod
}

// TestAFailedTokenRequestGivesItsPlaceBack proves that failed callbacks do not fill
// the places of the provider.
func TestAFailedTokenRequestGivesItsPlaceBack(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_800_000_000_000)
	h, _ := requestCookieFixture(t, now)
	h.signIn.exchanges = newExchanges()

	var provider SignInProvider

	provider.Method = failingMethod{RedirectMethod: nil}

	for n := range uint64(maxExchanges + 1) {
		var cb session.Callback

		cb.Pending = pendingOf("corp", n, now)

		if _, err := h.exchange(t.Context(), provider, cb); !errors.Is(err, errStubMethod) {
			t.Fatalf("callback %d = %v, want the error of the method", n, err)
		}
	}
}
