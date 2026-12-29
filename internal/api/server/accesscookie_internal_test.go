package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/session"
)

// The tests below send hostile claims straight to the re-issue and to the
// start of the sign-in state, as if each check before them failed.

// countingSealer counts the access cookies that it seals.
type countingSealer struct {
	session.Sealer

	seals int
}

// SealAccess counts the seal and returns a value.
func (s *countingSealer) SealAccess(_ context.Context, _ session.AccessClaims) (string, error) {
	s.seals++

	return "v1.sealed", nil
}

// unusedSessionStore is a session store that the tests never call.
type unusedSessionStore struct {
	session.Store
}

// reissueFixture returns a handler with a sign-in state at now, its sealer,
// and a caller of the stored session ses-1 with a passkey fact whose access
// cookie expires 30 seconds after now.
func reissueFixture(t *testing.T, now time.Time) (*Handler, *countingSealer, sessionCaller) {
	t.Helper()

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: unusedSessionStore{Store: nil}, Providers: nil, Inactivity: nil, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	sealer := &countingSealer{Sealer: nil, seals: 0}

	h := new(Handler)
	h.logger = slog.New(slog.DiscardHandler)
	h.signIn = new(signInState)
	h.signIn.sessions, h.signIn.sealer = sessions, sealer

	var m session.Match

	m.Session.ID, m.Session.PrincipalID, m.Session.CreatedAt = "ses-1", "prn-1", now.Add(-time.Hour)
	m.Generation, m.Session.Generation = 1, 1

	claims := session.AccessClaims{
		Claims:   sessionauth.ClaimsOf(m.Session, sessionauth.SignInPasskey, now.Add(-time.Minute)),
		IssuedAt: now.Add(-4*time.Minute - 30*time.Second), ExpiresAt: now.Add(30 * time.Second), KeyID: "",
	}

	caller := sessionCaller{
		Access: &claims, Match: m, Secret: session.Secret{},
		Fresh: sessionauth.FreshFact{MFAAt: claims.MFAAt, At: claims.FreshAt, Kind: claims.FreshKind},
	}

	return h, sealer, caller
}

// TestReissueAccessCookieHostile proves that the re-issue gives no new
// cookie to claims of another session or to an expired cookie, even when
// the caller carries a fact.
func TestReissueAccessCookieHostile(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	cases := map[string]func(c *sessionCaller){
		"claims of another stored session": func(c *sessionCaller) { c.Access.SignInID = "ses-2" },
		"claims of another person":         func(c *sessionCaller) { c.Access.PrincipalID = "prn-2" },
		"an expired cookie":                func(c *sessionCaller) { c.Access.ExpiresAt = now },
		"a cookie past its expiry":         func(c *sessionCaller) { c.Access.ExpiresAt = now.Add(-time.Second) },
	}

	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, sealer, caller := reissueFixture(t, now)
			change(&caller)

			rec := httptest.NewRecorder()
			h.reissueAccessCookie(t.Context(), rec, &caller)

			if sealer.seals != 0 || len(rec.Result().Cookies()) != 0 {
				t.Fatalf("re-issue: %d seals, cookies %v; want none", sealer.seals, rec.Result().Cookies())
			}
		})
	}

	t.Run("the cookie of the session near its expiry", func(t *testing.T) {
		t.Parallel()

		h, sealer, caller := reissueFixture(t, now)

		rec := httptest.NewRecorder()
		h.reissueAccessCookie(t.Context(), rec, &caller)

		if sealer.seals != 1 || len(rec.Result().Cookies()) != 1 {
			t.Fatalf("re-issue: %d seals, cookies %v; want one", sealer.seals, rec.Result().Cookies())
		}
	})
}

// TestNewSignInStateNeedsASealer proves that the sign-in state refuses a
// sign-in with no sealer of the access cookie, without the check of
// NewHandler in front of it.
func TestNewSignInStateNeedsASealer(t *testing.T) {
	t.Parallel()

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: unusedSessionStore{Store: nil}, Providers: nil, Inactivity: nil, Now: nil,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	cfg := new(SignIn)
	cfg.Sessions, cfg.Service = sessions, new(signinsvc.Service)

	_, err = newSignInState(cfg, installation.KindProduction)
	if !errors.Is(err, ErrMissingDependency) {
		t.Fatalf("newSignInState with no sealer = %v, want %v", err, ErrMissingDependency)
	}

	cfg.Sealer = &countingSealer{Sealer: nil, seals: 0}

	_, err = newSignInState(cfg, installation.KindProduction)
	if !errors.Is(err, ErrMissingDependency) || !strings.Contains(err.Error(), "request cookie") {
		t.Fatalf("newSignInState with no state sealer = %v, want %v", err, ErrMissingDependency)
	}
}

// TestNewSignInStateCountsTheExchangeLimit proves that the hook of the configuration
// gets each result of the limit.
func TestNewSignInStateCountsTheExchangeLimit(t *testing.T) {
	t.Parallel()

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: unusedSessionStore{Store: nil}, Providers: nil, Inactivity: nil, Now: nil,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	var seen []ExchangeLimit

	cfg := new(SignIn)
	cfg.Sessions, cfg.Service = sessions, new(signinsvc.Service)
	cfg.Sealer, cfg.StateSealer = &countingSealer{Sealer: nil, seals: 0}, new(stubStateSealer)
	cfg.OnExchangeLimit = func(l ExchangeLimit) { seen = append(seen, l) }

	state, err := newSignInState(cfg, installation.KindProduction)
	if err != nil {
		t.Fatalf("newSignInState: %v", err)
	}

	if state == nil {
		t.Fatal("newSignInState returned no state")
	}

	state.exchanges.onLimit(ExchangeRefused)

	if len(seen) != 1 || seen[0] != ExchangeRefused {
		t.Errorf("hook calls = %v, want %v", seen, ExchangeRefused)
	}
}
