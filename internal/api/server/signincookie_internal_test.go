package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// errRing is the failure of the key ring in stubStateSealer.
var errRing = errors.New("the ring does not answer")

// stubStateSealer opens each request cookie as claims, whatever its value is,
// or fails each call with err. So a test reaches the checks behind the sealer.
type stubStateSealer struct {
	session.StateSealer

	err    error
	claims session.RequestClaims
}

// SealRequest returns the error of the stub.
func (s stubStateSealer) SealRequest(context.Context, session.RequestClaims) (string, error) {
	return "sealed", s.err
}

// OpenRequest returns the claims and the error of the stub.
func (s stubStateSealer) OpenRequest(context.Context, string, time.Time) (session.RequestClaims, error) {
	return s.claims, s.err
}

// requestCookieFixture returns a handler whose sessions run at
// now, and the start of one sign-in through the provider corp.
func requestCookieFixture(t *testing.T, now time.Time) (*Handler, session.Begin) {
	t.Helper()

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: unusedSessionStore{Store: nil}, Providers: nil, Inactivity: nil,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	state, err := session.NewSecret()
	if err != nil {
		t.Fatalf("state: %v", err)
	}

	h := new(Handler)
	h.signIn = new(signInState)
	h.signIn.sessions = sessions

	return h, session.Begin{
		State: state, Provider: "corp", Nonce: strings.Repeat("n", 43), Verifier: strings.Repeat("v", 43),
		ReturnPath: "/console", MaxAge: 0, HasMaxAge: false,
	}
}

// TestStartFailsClosedWhenTheRingFails proves that a start with no key ring
// gives no cookie value, and that its error is not the one of a return path.
func TestStartFailsClosedWhenTheRingFails(t *testing.T) {
	t.Parallel()

	h, in := requestCookieFixture(t, time.UnixMilli(1_800_000_000_000))

	var none session.RequestClaims

	h.signIn.stateSealer = stubStateSealer{StateSealer: nil, err: errRing, claims: none}

	value, err := h.sealSignInRequest(t.Context(), in)
	if value != "" || !errors.Is(err, errRing) || errors.Is(err, errReturnPath) {
		t.Fatalf("seal = %q, %v; want no value and the error of the ring", value, err)
	}
}

// TestCallbackRefusesWithoutHelpOfTheSealer proves that the callback refuses
// hostile claims that a sealer opened, and each cookie when the ring fails.
func TestCallbackRefusesWithoutHelpOfTheSealer(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_800_000_000_000)

	for name, change := range map[string]func(*stubStateSealer){
		"the ring fails":   func(s *stubStateSealer) { s.err = errRing },
		"another state":    func(s *stubStateSealer) { s.claims.StateDigest[0] ^= 1 },
		"another provider": func(s *stubStateSealer) { s.claims.Request.Provider = "partner" },
		"an expired request": func(s *stubStateSealer) {
			s.claims.Request.CreatedAt = now.Add(-session.RequestLifetime)
			s.claims.Request.ExpiresAt = now
		},
		"a life that is too long": func(s *stubStateSealer) {
			s.claims.Request.ExpiresAt = now.Add(session.RequestLifetime + time.Millisecond)
		},
		"a return path to another host": func(s *stubStateSealer) { s.claims.Request.ReturnPath = "//evil.example/" },
	} {
		h, in := requestCookieFixture(t, now)

		claims, err := h.signIn.sessions.NewRequest(in)
		if err != nil {
			t.Fatalf("claims: %v", err)
		}

		stub := stubStateSealer{StateSealer: nil, err: nil, claims: claims}
		provider := SignInProvider{
			Method: nil, ID: "corp", DisplayName: "", Issuer: "", ClientID: "", Scopes: nil, AutoCreate: false,
			Stored: false,
		}

		h.signIn.stateSealer = stub
		if cb := h.parseCallback(callbackRequest(t, in.State), provider); cb.err != nil || cb.returnPath != "/console" {
			t.Fatalf("callback of the browser that started = %+v, want its return path", cb)
		}

		change(&stub)
		h.signIn.stateSealer = stub

		cb := h.parseCallback(callbackRequest(t, in.State), provider)
		if !errors.Is(cb.err, session.ErrRequestBinding) || cb.returnPath != "" || cb.callback.Pending != nil {
			t.Errorf("callback with %s = %+v, want a refusal with no request", name, cb)
		}
	}
}

// callbackRequest returns a callback with state in its query and a sign-in
// cookie.
func callbackRequest(t *testing.T, state session.Secret) *http.Request {
	t.Helper()

	q := url.Values{"state": {state.Reveal()}, "code": {"c"}}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/sign-in/corp/callback?"+q.Encode(),
		http.NoBody)
	r.AddCookie(browserCookie(SignInCookie, "sealed", session.RequestLifetime, http.SameSiteLaxMode))

	return r
}
