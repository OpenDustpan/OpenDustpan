package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// strictSealer is a sealer that needs a live context, as a key ring that reads
// its keys from the store does.
type strictSealer struct {
	signinchallenge.Sealer
}

func (s strictSealer) OpenChallenge(
	ctx context.Context, raw string, now time.Time,
) (signinchallenge.Claims, error) {
	if err := ctx.Err(); err != nil {
		var none signinchallenge.Claims

		return none, err
	}

	c, err := s.Sealer.OpenChallenge(ctx, raw, now)
	if err != nil {
		return c, fmt.Errorf("open: %w", err)
	}

	return c, nil
}

// leave sends the end of a sign-in for a client that closed its connection.
func (e *passkeySignInEnv) leave(t *testing.T, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	gone, cancel := context.WithCancel(t.Context())
	cancel()

	req := httptest.NewRequestWithContext(gone, http.MethodPost, signInFinishTarget, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	if cookie != nil {
		req.AddCookie(cookie)
	}

	rec := httptest.NewRecorder()
	e.f.handler.ServeHTTP(rec, req)

	return rec
}

// failedEnd returns the body of an end of the account ana with a bad signature.
func (e *passkeySignInEnv) failedEnd(t *testing.T) string {
	t.Helper()

	response, err := e.auth.Assert(e.ana, badSignature(webauthntest.For(e.begin(t))))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	return signInFinishBody(t, response, "")
}

// TestPasskeySignInOfAClientThatLeft sends ends that the server refuses for a
// client that closed its connection. Each one writes its entry and spends one
// unit of the failure budget, as for a client that waits.
func TestPasskeySignInOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		send func(t *testing.T, e *passkeySignInEnv) *httptest.ResponseRecorder
	}{
		{"no cookie", func(t *testing.T, e *passkeySignInEnv) *httptest.ResponseRecorder {
			t.Helper()

			_, body := e.goodFinish(t)

			return e.leave(t, body, nil)
		}},
		{"changed cookie", func(t *testing.T, e *passkeySignInEnv) *httptest.ResponseRecorder {
			t.Helper()

			cookie, body := e.goodFinish(t)
			changed := *cookie
			changed.Value = "x" + cookie.Value

			return e.leave(t, body, &changed)
		}},
		{"bad signature", func(t *testing.T, e *passkeySignInEnv) *httptest.ResponseRecorder {
			t.Helper()

			body := e.failedEnd(t)

			return e.leave(t, body, e.cookie)
		}},
		{"replay", func(t *testing.T, e *passkeySignInEnv) *httptest.ResponseRecorder {
			t.Helper()

			cookie, body := e.goodFinish(t)
			signedIn(t, "first use", e.post(t, signInFinishTarget, body, nil))

			return e.leave(t, body, cookie)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, _ *sqlite.Store) {
				in.ChallengeSealer = strictSealer{Sealer: in.ChallengeSealer}
			})
			before := lastSequence(serverEntries(t, e.f.store))
			want(t, tc.name, tc.send(t, e), http.StatusUnauthorized, errcode.MFASignInFailed)

			if n := e.failures.count(); n != 1 {
				t.Errorf("failures of the address = %d, want 1", n)
			}

			if fresh := entriesAfter(serverEntries(t, e.f.store), before); !hasRefusal(fresh) {
				t.Errorf("entries = %+v, want the refusal", fresh)
			}
		})
	}
}

// TestPasskeySignInOfAClientThatLeftRaisesTheAlert checks that failed
// assertions for a break-glass account raise the alert, also when the client
// closes each connection.
func TestPasskeySignInOfAClientThatLeftRaisesTheAlert(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)

	for range authgate.BreakGlassAlertLimit {
		body := e.failedEnd(t)
		want(t, "failed assertion", e.leave(t, body, e.cookie), http.StatusUnauthorized, errcode.MFASignInFailed)
	}

	if n := len(e.failedAssertionAlerts(t)); n != 1 {
		t.Fatalf("alerts = %d, want 1", n)
	}
}

// budgetRefusals returns the entries after mark of a refusal of a budget.
func (e *passkeySignInEnv) budgetRefusals(t *testing.T, mark int64) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	fresh := entriesAfter(serverEntries(t, e.f.store), mark)
	for i := range fresh {
		if fresh[i].Action == string(session.ActionSignIn) && fresh[i].Outcome == audit.OutcomeDenied &&
			fresh[i].Subject == "sign-in:passkey" && strings.Contains(fresh[i].Reason, "too many passkey sign-ins") {
			out = append(out, fresh[i])
		}
	}

	return out
}

// TestPasskeySignInOverTheBudgetIsRecorded sends many requests over each
// budget. Each address gets one entry in the window, and the refusals of one
// address do not hide those of another. A refusal of a request of another site
// keeps its own entry.
func TestPasskeySignInOverTheBudgetIsRecorded(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, target, body string
		starts             bool
	}{
		{name: "starts", target: signInBeginTarget, body: "", starts: true},
		{name: "failures at the start", target: signInBeginTarget, body: "", starts: false},
		{name: "failures at the end", target: signInFinishTarget, body: "{}", starts: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newPasskeySignInEnv(t)
			if tc.starts {
				e.begins.refuse = true
			} else {
				e.failures.refuse = true
			}

			mark := lastSequence(serverEntries(t, e.f.store))
			e.remote = "198.51.100.7:4000"
			foreign := http.Header{"Origin": {"https://attacker.example.net"}, "Sec-Fetch-Site": {"cross-site"}}
			want(t, "another site", e.post(t, tc.target, tc.body, foreign), http.StatusUnauthorized, "")

			for _, remote := range []string{"198.51.100.7:4000", "203.0.113.9:4000"} {
				e.remote = remote

				for range 20 {
					want(t, tc.name, e.post(t, tc.target, tc.body, nil), http.StatusTooManyRequests, "")
				}
			}

			got := e.budgetRefusals(t, mark)
			if len(got) != 2 || got[0].SourceIP == got[1].SourceIP {
				t.Fatalf("entries = %+v, want one for each of the 2 addresses", got)
			}
		})
	}
}
