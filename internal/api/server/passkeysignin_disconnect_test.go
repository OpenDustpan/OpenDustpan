package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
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

		return none, fmt.Errorf("read the keys: %w", err)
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
			cookie.Value = "x" + cookie.Value

			return e.leave(t, body, cookie)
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

// sendMany sends 20 requests from each of 2 addresses, and fails the test
// unless each one gets the answer.
func (e *passkeySignInEnv) sendMany(t *testing.T, target, body string, status int, code string) {
	t.Helper()

	for _, remote := range []string{"198.51.100.7:4000", "203.0.113.9:4000"} {
		e.remote = remote

		for range 20 {
			want(t, "request of "+remote, e.post(t, target, body, nil), status, code)
		}
	}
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

			e.sendMany(t, tc.target, tc.body, http.StatusTooManyRequests, "")

			got := e.budgetRefusals(t, mark)
			if len(got) != 2 || got[0].SourceIP == got[1].SourceIP {
				t.Fatalf("entries = %+v, want one for each of the 2 addresses", got)
			}
		})
	}
}

// leaveAfter sends a good response of cred with the reason for a client that
// closed its connection, and returns the answer with the new audit entries.
func (e *passkeySignInEnv) leaveAfter(
	t *testing.T, cred *webauthntest.Credential, reason string,
) (*httptest.ResponseRecorder, []audit.Entry) {
	t.Helper()

	response, err := e.auth.Assert(cred, webauthntest.For(e.begin(t)))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	mark := lastSequence(serverEntries(t, e.f.store))
	rec := e.leave(t, signInFinishBody(t, response, reason), e.cookie)

	return rec, entriesAfter(serverEntries(t, e.f.store), mark)
}

// TestPasskeySignInOfADisabledPersonThatLeft sends a good response of a
// disabled person for a client that closed its connection. The refusal writes
// its entry and spends one unit of the failure budget.
func TestPasskeySignInOfADisabledPersonThatLeft(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	if err := e.f.store.DisablePrincipal(t.Context(), "prn-lena", disableEntry()); err != nil {
		t.Fatalf("disable: %v", err)
	}

	rec, fresh := e.leaveAfter(t, e.lena, "")
	want(t, "disabled person", rec, http.StatusUnauthorized, errcode.MFASignInFailed)

	if !hasRefusal(fresh) || e.failures.count() != 1 {
		t.Errorf("entries = %+v, failures = %d, want the refusal and 1", fresh, e.failures.count())
	}
}

// TestPasskeySignInOfABreakGlassAccountThatLeft sends a good response of a
// break-glass account with no reason for a client that closed its connection.
// The refusal writes its entry.
func TestPasskeySignInOfABreakGlassAccountThatLeft(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	rec, fresh := e.leaveAfter(t, e.ana, "")
	want(t, "no reason", rec, http.StatusBadRequest, errcode.MFABreakGlassReasonRequired)

	if !hasRefusal(fresh) {
		t.Errorf("entries = %+v, want the refusal", fresh)
	}
}

// TestPasskeySignInOfAGoodClientThatLeft sends a good response for a client
// that closed its connection. The response is used up, and the log shows the
// session.
func TestPasskeySignInOfAGoodClientThatLeft(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	rec, fresh := e.leaveAfter(t, e.lena, "")
	signedIn(t, "good sign-in", rec)

	if !slices.ContainsFunc(fresh, func(a audit.Entry) bool {
		return a.Action == string(session.ActionSignIn) && a.Outcome == audit.OutcomeSuccess
	}) {
		t.Errorf("entries = %+v, want the start of the session", fresh)
	}
}

// TestPasskeySignInInvalidReasonIsNoFlood sends many ends with an invalid
// reason, each with its own start. They spend no unit of a budget, so the limiter of the
// refusals bounds the entries: one for each address in the window.
func TestPasskeySignInInvalidReasonIsNoFlood(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	mark := lastSequence(serverEntries(t, e.f.store))
	body := signInFinishBody(t, []byte("{}"), "\u200b")

	for _, e.remote = range []string{"198.51.100.7:4000", "203.0.113.9:4000"} {
		for range 20 {
			e.begin(t)
			want(t, "invalid reason", e.post(t, signInFinishTarget, body, nil), http.StatusBadRequest,
				errcode.MFABreakGlassReasonRequired)
		}
	}

	n := len(entriesAfter(serverEntries(t, e.f.store), mark))
	if n != 2 || e.freeRefusals(t, mark, "reason not valid") != 2 {
		t.Errorf("entries = %d, want one for each of the 2 addresses", n)
	}

	if e.failures.count() != 0 {
		t.Errorf("failures = %d, want 0", e.failures.count())
	}
}

// TestPasskeySignInBreakGlassLimitOfAClientThatLeft signs a break-glass account
// in for a client that closed its connection. The read of the session limit
// does not fail for that, so the log holds no false fault.
func TestPasskeySignInBreakGlassLimitOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)

	var failed atomic.Int32

	read := func(ctx context.Context) (time.Duration, error) {
		if err := ctx.Err(); err != nil {
			return 0, fmt.Errorf("read the limit: %w", err)
		}

		return time.Hour, nil
	}
	if err := e.f.sessions.SetBreakGlassLimit(read, func(context.Context, error) { failed.Add(1) }); err != nil {
		t.Fatalf("SetBreakGlassLimit() = %v", err)
	}

	rec, _ := e.leaveAfter(t, e.ana, breakGlassReasonText)
	signedIn(t, "break-glass sign-in", rec)

	if n := failed.Load(); n != 0 {
		t.Errorf("failed reads of the limit = %d, want 0", n)
	}
}

// TestPasskeySignInRefusalsKeepTheirOwnEntry sends each refusal that spends no
// unit of a budget from one address. Each cause has its own entry in the
// window.
func TestPasskeySignInRefusalsKeepTheirOwnEntry(t *testing.T) {
	t.Parallel()

	sealer := &downSealer{Sealer: nil, seal: false, open: false}
	e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, _ *sqlite.Store) {
		sealer.Sealer = in.ChallengeSealer
		in.ChallengeSealer = sealer
	})
	cookie, body := e.goodFinish(t)
	mark := lastSequence(serverEntries(t, e.f.store))

	sealer.open = false
	want(t, "invalid reason", e.post(t, signInFinishTarget, signInFinishBody(t, []byte("{}"), "\u200b"), nil),
		http.StatusBadRequest, errcode.MFABreakGlassReasonRequired)

	sealer.open = true
	e.cookie = cookie
	want(t, "outage", e.post(t, signInFinishTarget, body, nil), http.StatusServiceUnavailable, errcode.MFAUnavailable)

	sealer.open, e.failures.refuse = false, true
	want(t, "budget", e.post(t, signInFinishTarget, body, nil), http.StatusTooManyRequests, "")

	got := []int{
		e.freeRefusals(t, mark, "reason not valid"), e.freeRefusals(t, mark, "challenge cookie cannot be opened"),
		len(e.budgetRefusals(t, mark)),
	}
	if !slices.Equal(got, []int{1, 1, 1}) {
		t.Errorf("entries of the invalid reason, the outage and the budget = %v, want 1 each", got)
	}
}

// TestPasskeySignInCountEntryNamesTheCause sends many refusals of each cause that
// shares entries. The entry with the count names the code of its own cause, so an
// administrator can tell an outage from a flood.
func TestPasskeySignInCountEntryNamesTheCause(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body, action, object string
		status                     int
		spent, down                bool
	}{
		{
			name: "spent budget", body: "{}", action: string(session.ActionSignIn),
			object: "installation/server:sign-in:passkey:budget", status: http.StatusTooManyRequests, spent: true, down: false,
		},
		{
			name: "invalid reason", body: signInFinishBody(t, []byte("{}"), "\u200b"), action: "passkey.sign-in-refused",
			object: "installation/server:sign-in:passkey:reason", status: http.StatusBadRequest, spent: false, down: false,
		},
		{
			name: "outage", body: "{}", action: "passkey.sign-in-refused",
			object: "installation/server:sign-in:passkey:cookie", status: http.StatusServiceUnavailable, spent: false, down: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, _ *sqlite.Store) {
				in.ChallengeSealer = downSealer{Sealer: in.ChallengeSealer, seal: false, open: tc.down}
			})
			e.failures.refuse = tc.spent
			mark := lastSequence(serverEntries(t, e.f.store))

			for range 3 {
				if !tc.spent {
					e.begin(t)
				}

				want(t, tc.name, e.post(t, signInFinishTarget, tc.body, nil), tc.status, "")
			}

			e.f.handler.FlushRefusals(t.Context())

			got := entriesAfter(serverEntries(t, e.f.store), mark)
			if len(got) != 2 || got[0].Action != tc.action || got[0].Object != tc.object ||
				!strings.HasPrefix(got[0].Reason, "2 further refusals") {
				t.Fatalf("entries = %+v, want one refusal and then a count of 2 for %s", got, tc.object)
			}
		})
	}
}

// TestPasskeySignInStartOutageIsNoFlood sends many starts while the key ring
// cannot seal. The address gets one entry, with the cause.
func TestPasskeySignInStartOutageIsNoFlood(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, _ *sqlite.Store) {
		in.ChallengeSealer = downSealer{Sealer: in.ChallengeSealer, seal: true, open: false}
	})
	mark := lastSequence(serverEntries(t, e.f.store))

	for range 20 {
		want(t, "start", e.post(t, signInBeginTarget, "", nil), http.StatusServiceUnavailable, errcode.MFAUnavailable)
	}

	n := len(entriesAfter(serverEntries(t, e.f.store), mark))
	if n != 1 || e.freeRefusals(t, mark, "challenge cannot be made or sealed") != 1 {
		t.Errorf("entries = %d, want one with the cause", n)
	}
}

// TestPasskeySignInOfADisabledPersonIsNoFlood sends many good responses of a
// disabled person from an address with a spent failure budget. They get the
// answer of a failed sign-in and make one entry.
func TestPasskeySignInOfADisabledPersonIsNoFlood(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	if err := e.f.store.DisablePrincipal(t.Context(), "prn-lena", disableEntry()); err != nil {
		t.Fatalf("disable: %v", err)
	}

	e.failures.refuse = true
	mark := lastSequence(serverEntries(t, e.f.store))

	for range 10 {
		want(t, "disabled person", e.signIn(t, e.lena, "", nil, nil), http.StatusUnauthorized, errcode.MFASignInFailed)
	}

	n := len(entriesAfter(serverEntries(t, e.f.store), mark))
	if n != 1 || e.freeRefusals(t, mark, "no failure budget left") != 1 {
		t.Errorf("entries = %d, want one for all the refusals", n)
	}
}
