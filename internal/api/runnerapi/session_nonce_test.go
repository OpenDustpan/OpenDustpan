package runnerapi_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/runner"
)

// nonceCounter counts the nonces that the session store keeps.
type nonceCounter struct {
	runner.SessionStore

	kept atomic.Int64
}

func (c *nonceCounter) UseNonce(ctx context.Context, subject, nonce string, expires, now time.Time) error {
	c.kept.Add(1)

	return c.SessionStore.UseNonce(ctx, subject, nonce, expires, now)
}

// newNonceCounter returns a counter with no store. withCounter sets it.
func newNonceCounter() *nonceCounter {
	return &nonceCounter{SessionStore: nil, kept: atomic.Int64{}}
}

// counted returns a session environment whose store counts the nonces.
func counted(t *testing.T, b backend) (*sessionEnv, *nonceCounter) {
	t.Helper()

	counter := newNonceCounter()
	s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		counter.SessionStore = cfg.Handoffs
		cfg.Handoffs = counter
	})

	return s, counter
}

// TestSessionExchangeKeepsNonceOnlyForALiveToken sends session exchanges
// that pass every check of the proof with a key of the caller: the token is
// made up, expired, or its claim is lost. None keeps a nonce row. A live
// token keeps one. The test fails when the token check before the nonce is
// removed.
func TestSessionExchangeKeepsNonceOnlyForALiveToken(t *testing.T) {
	t.Parallel()

	changes := map[string]func(s *sessionEnv, x *exchange){
		"made-up token": func(_ *sessionEnv, x *exchange) {
			x.token = runner.HandoffTokenPrefix + strings.Repeat("b", 64)
		},
		"expired token": func(s *sessionEnv, x *exchange) {
			s.clock.advance(runner.HandoffTokenTTL + time.Second)
			x.at = s.clock.now()
		},
		"lost claim": func(s *sessionEnv, _ *exchange) { s.lapse(s.work.Operation) },
		"live token": func(*sessionEnv, *exchange) {},
	}

	for _, b := range wiringBackends() {
		for name, change := range changes {
			t.Run(b.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				s, counter := counted(t, b)
				x := s.newExchange(s.runner.handoff(s.work.Operation))
				change(s, &x)

				before := counter.kept.Load()
				status, body := s.sendExchange(x)

				want, wantStatus := int64(0), http.StatusUnauthorized
				if name == "live token" {
					want, wantStatus = 1, http.StatusOK
				}

				if got := counter.kept.Load() - before; got != want {
					t.Fatalf("the exchange (%d %s) kept %d nonces, want %d", status, body, got, want)
				}

				if (status == http.StatusOK) != (wantStatus == http.StatusOK) {
					t.Fatalf("exchange = %d %s, want a refusal only for a token that is not live", status, body)
				}
			})
		}
	}
}

// CheckHandoffToken passes the check to the wrapped store.
func (c *nonceCounter) CheckHandoffToken(
	ctx context.Context,
	sum string,
	kind runner.SessionKind,
	now time.Time,
) error {
	return forwardHandoffCheck(ctx, c.SessionStore, sum, kind, now)
}
