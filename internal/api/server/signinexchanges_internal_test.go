package server

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/session"
)

// exchangeStart is the time at which the sign-in requests of the tests start.
func exchangeStart() time.Time { return time.UnixMilli(1_800_000_000_000) }

// pendingOf returns a sign-in request with the number n of the provider id that
// started at the time at.
func pendingOf(id string, n uint64, at time.Time) *session.PendingRedirect {
	p := new(session.PendingRedirect)
	p.ProviderID, p.StartedAt = id, at
	binary.BigEndian.PutUint64(p.StateDigest[:], n+1)

	return p
}

// fill takes every place of the provider id in e, and returns the functions that
// give them back.
func fill(t *testing.T, e *exchanges, id string) []func() {
	t.Helper()

	ends := make([]func(), 0, maxExchanges)

	for n := range uint64(maxExchanges) {
		end, err := e.begin(t.Context(), pendingOf(id, n, exchangeStart()), exchangeStart())
		if err != nil {
			t.Fatalf("token request %d: %v", n, err)
		}

		ends = append(ends, end)
	}

	return ends
}

// TestAStateGivesOneTokenRequest proves that a state works once, also after its
// token request ended, and that it does not work after the request expired. The
// entry of an expired request goes.
func TestAStateGivesOneTokenRequest(t *testing.T) {
	t.Parallel()

	now := exchangeStart()
	e := newExchanges(nil)

	if _, err := e.begin(t.Context(), nil, now); !errors.Is(err, session.ErrRequestBinding) {
		t.Fatalf("callback with no request = %v, want ErrRequestBinding", err)
	}

	end, err := e.begin(t.Context(), pendingOf("corp", 1, now), now)
	if err != nil {
		t.Fatalf("first use: %v", err)
	}

	end()

	last := now.Add(session.RequestLifetime - time.Nanosecond)
	if _, err := e.begin(t.Context(), pendingOf("corp", 1, now), last); !errors.Is(err, session.ErrReplay) {
		t.Fatalf("second use = %v, want ErrReplay", err)
	}

	expired := now.Add(session.RequestLifetime)
	if _, err := e.begin(t.Context(), pendingOf("corp", 1, now), expired); !errors.Is(err, session.ErrRequestBinding) {
		t.Fatalf("use at the expiry = %v, want ErrRequestBinding", err)
	}

	if _, err := e.begin(t.Context(), pendingOf("corp", 2, last), expired); err != nil {
		t.Fatalf("use of another state: %v", err)
	}

	if len(e.used) != 1 || len(e.order) != 1 {
		t.Fatalf("%d states and %d entries after the first one ended, want 1 and 1", len(e.used), len(e.order))
	}
}

// TestUsedStatesAreBounded proves that the memory of the used states does not
// grow without limit.
func TestUsedStatesAreBounded(t *testing.T) {
	t.Parallel()

	e := newExchanges(nil)

	for n := range uint64(maxUsedStates + 5) {
		end, err := e.begin(t.Context(), pendingOf("corp", n, exchangeStart()), exchangeStart())
		if err != nil {
			t.Fatalf("token request %d: %v", n, err)
		}

		end()
	}

	if len(e.used) != maxUsedStates || len(e.order) != maxUsedStates {
		t.Fatalf("%d states and %d entries, want %d", len(e.used), len(e.order), maxUsedStates)
	}
}

// TestABusyProviderRefusesAfterTheWait proves that a callback over the limit waits
// and is then refused, that the hook sees both, and that another provider has its
// own places.
func TestABusyProviderRefusesAfterTheWait(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var seen []ExchangeLimit

		e := newExchanges(func(l ExchangeLimit) { seen = append(seen, l) })
		fill(t, e, "corp")

		_, err := e.begin(t.Context(), pendingOf("partner", maxExchanges, exchangeStart()), exchangeStart())
		if err != nil {
			t.Fatalf("token request to another provider: %v", err)
		}

		if len(seen) != 0 {
			t.Fatalf("hook calls below the limit = %v, want none", seen)
		}

		// A longer wait gives the error of the context.
		ctx, cancel := context.WithTimeout(t.Context(), exchangeWait+time.Nanosecond)
		defer cancel()

		_, err = e.begin(ctx, pendingOf("corp", maxExchanges+1, exchangeStart()), exchangeStart())
		if !errors.Is(err, errProviderBusy) || !errors.Is(err, session.ErrMethodUnavailable) {
			t.Fatalf("token request over the limit = %v, want errProviderBusy", err)
		}

		if want := []ExchangeLimit{ExchangeWaited, ExchangeRefused}; !slices.Equal(seen, want) {
			t.Errorf("hook calls = %v, want %v", seen, want)
		}
	})
}

// TestWaitingCallbacksGetTheirPlacesInOrder proves that a place that comes free goes
// at once to the callback that waited longest.
func TestWaitingCallbacksGetTheirPlacesInOrder(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const waiting = 5

		e := newExchanges(nil)
		ends := fill(t, e, "corp")
		got := make(chan uint64, waiting)

		for n := range uint64(waiting) {
			go func() {
				p := pendingOf("corp", maxExchanges+n, exchangeStart())
				if _, err := e.begin(t.Context(), p, exchangeStart()); err == nil {
					got <- n
				}
			}()

			synctest.Wait()
		}

		for want := range uint64(waiting) {
			ends[want]()
			synctest.Wait()

			select {
			case n := <-got:
				if n != want {
					t.Fatalf("place %d went to the callback %d", want, n)
				}
			default:
				t.Fatalf("place %d went to nobody", want)
			}
		}
	})
}

// TestAWaitEndsWithItsRequest proves that a callback whose browser goes away stops
// to wait at once and takes no place.
func TestAWaitEndsWithItsRequest(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newExchanges(nil)
		ends := fill(t, e, "corp")

		ctx, cancel := context.WithTimeout(t.Context(), exchangeWait-time.Nanosecond)
		defer cancel()

		_, err := e.begin(ctx, pendingOf("corp", maxExchanges, exchangeStart()), exchangeStart())
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, session.ErrMethodUnavailable) {
			t.Fatalf("wait of a request that ended = %v, want the end of its context", err)
		}

		if errors.Is(err, errProviderBusy) {
			t.Error("the end of the request reads as a busy provider")
		}

		for _, end := range ends {
			end()
		}

		if n := len(e.places["corp"]); n != 0 {
			t.Errorf("%d places in use after each request ended, want 0", n)
		}
	})
}

// errStubMethod is the failure of stubMethod.
var errStubMethod = errors.New("the method failed")

// stubMethod is a redirect method that waits for hold, when it has one, and refuses
// each callback with the subject "alice".
type stubMethod struct {
	session.RedirectMethod

	hold chan struct{}
}

// Finish returns errStubMethod.
func (m stubMethod) Finish(context.Context, session.Callback) (session.Assertion, error) {
	if m.hold != nil {
		<-m.hold
	}

	var a session.Assertion

	a.Subject = "alice"

	return a, errStubMethod
}

// exchangeOf calls h.exchange with the callback number n of the provider "corp".
func exchangeOf(t *testing.T, h *Handler, m stubMethod, n uint64) (session.Assertion, error) {
	t.Helper()

	var (
		provider SignInProvider
		cb       session.Callback
	)

	provider.Method = m
	cb.Pending = pendingOf("corp", n, exchangeStart())

	return h.exchange(t.Context(), provider, cb)
}

// TestAFailedTokenRequestGivesItsPlaceBack proves that failed callbacks do not fill
// the places of the provider, and that the subject of a refusal goes back.
func TestAFailedTokenRequestGivesItsPlaceBack(t *testing.T) {
	t.Parallel()

	h, _ := requestCookieFixture(t, exchangeStart())
	h.signIn.exchanges = newExchanges(nil)

	for n := range uint64(maxExchanges + 1) {
		a, err := exchangeOf(t, h, stubMethod{RedirectMethod: nil, hold: nil}, n)
		if !errors.Is(err, errStubMethod) || a.Subject != "alice" {
			t.Fatalf("callback %d = %q, %v; want alice and the error of the method", n, a.Subject, err)
		}
	}
}

// TestATokenRequestKeepsItsPlaceUntilItEnds proves that the limit counts the calls of
// the method that run.
func TestATokenRequestKeepsItsPlaceUntilItEnds(t *testing.T) {
	t.Parallel()

	h, _ := requestCookieFixture(t, exchangeStart())
	h.signIn.exchanges = newExchanges(nil)

	synctest.Test(t, func(t *testing.T) {
		m := stubMethod{RedirectMethod: nil, hold: make(chan struct{})}

		var wg sync.WaitGroup

		for n := range uint64(maxExchanges) {
			wg.Go(func() {
				if _, err := exchangeOf(t, h, m, n); !errors.Is(err, errStubMethod) {
					t.Errorf("callback %d = %v, want the error of the method", n, err)
				}
			})
		}

		synctest.Wait()

		if _, err := exchangeOf(t, h, m, maxExchanges); !errors.Is(err, errProviderBusy) {
			t.Errorf("callback over the limit = %v, want errProviderBusy", err)
		}

		close(m.hold)
		wg.Wait()
	})
}

// TestABusyProviderCostsNoBudget proves that the answer to a callback with no place
// names a retry, and that the address keeps its budget.
func TestABusyProviderCostsNoBudget(t *testing.T) {
	t.Parallel()

	h, _ := requestCookieFixture(t, exchangeStart())
	failed := false
	unit := authgate.NewUnit(func() { failed = true }, func() {})
	rec := httptest.NewRecorder()

	h.answerSignInError(t.Context(), rec, unit, errProviderBusy)

	if failed {
		t.Error("the refusal took a unit of the budget")
	}

	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
		t.Errorf("answer = %d with Retry-After %q, want 503 and 5", rec.Code, rec.Header().Get("Retry-After"))
	}

	if body := rec.Body.String(); !strings.Contains(body, `"errorCode":"`+errcode.SignInProviderBusy+`"`) {
		t.Errorf("answer = %s, want the code %s", body, errcode.SignInProviderBusy)
	}
}
