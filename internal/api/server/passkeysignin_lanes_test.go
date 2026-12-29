package server_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/webauthntest"
)

// TestPasskeySignInChallengeGivesOneTry sends a bad response, and then a good
// one for the same challenge. The second end gets no check of its signature,
// also when the browser kept the cookie.
func TestPasskeySignInChallengeGivesOneTry(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	challenge := e.begin(t)
	cookie := e.cookie

	response, err := e.auth.Assert(e.lena, webauthntest.For(challenge))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	good := signInFinishBody(t, response, "")

	bad, err := e.auth.Assert(e.lena, badSignature(webauthntest.For(challenge)))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	want(t, "bad response", e.post(t, signInFinishTarget, signInFinishBody(t, bad, ""), nil),
		http.StatusUnauthorized, errcode.MFASignInFailed)

	e.cookie = cookie
	mark := lastSequence(serverEntries(t, e.f.store))
	rec := e.post(t, signInFinishTarget, good, nil)

	want(t, "second try", rec, http.StatusUnauthorized, errcode.MFASignInFailed)
	noSession(t, "second try", rec)

	if got := e.causeOf(t, mark); got != "challenge used before" {
		t.Errorf("cause = %q, want the used challenge", got)
	}

	if e.failures.count() != 2 {
		t.Errorf("failures = %d, want 2", e.failures.count())
	}
}

// busyService answers ErrBusy to each end while busy is true. It counts the
// ends.
type busyService struct {
	apiserver.PasskeySignInService

	ends int
	busy bool
}

func (s *busyService) FinishSignIn(
	ctx context.Context, a mfasvc.Actor, end *mfasvc.SignInEnd,
) (mfasvc.SignedIn, error) {
	s.ends++

	if s.busy {
		var none mfasvc.SignedIn

		return none, fmt.Errorf("lane: %w", mfasvc.ErrBusy)
	}

	got, err := s.PasskeySignInService.FinishSignIn(ctx, a, end)
	if err != nil {
		return got, fmt.Errorf("finish: %w", err)
	}

	return got, nil
}

// newBusyEnv returns an environment whose service has no free place.
func newBusyEnv(t *testing.T) (*passkeySignInEnv, *busyService) {
	t.Helper()

	svc := &busyService{PasskeySignInService: nil, ends: 0, busy: true}
	e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, _ *sqlite.Store) {
		svc.PasskeySignInService = in.PasskeySignIn
		in.PasskeySignIn = svc
	})

	return e, svc
}

// TestPasskeySignInBusyKeepsTheChallenge ends a sign-in many times while no
// place is free. Each answer names the time to wait and keeps the cookie, and
// all of them make one audit entry. The same response then signs the person in.
func TestPasskeySignInBusyKeepsTheChallenge(t *testing.T) {
	t.Parallel()

	e, svc := newBusyEnv(t)
	_, body := e.goodFinish(t)
	mark := lastSequence(serverEntries(t, e.f.store))

	for range 5 {
		rec := e.post(t, signInFinishTarget, body, nil)
		want(t, "no free place", rec, http.StatusServiceUnavailable, errcode.MFASignInBusy)

		if rec.Header().Get("Retry-After") != "1" || rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("headers = %v, want Retry-After 1 and no cookie", rec.Header())
		}
	}

	if n := e.freeRefusals(t, mark, "no place for the check"); n != 1 || e.failures.count() != 0 {
		t.Errorf("entries = %d, failures = %d, want 1 and 0", n, e.failures.count())
	}

	svc.busy = false

	signedIn(t, "the same response with a free place", e.post(t, signInFinishTarget, body, nil))
}

// TestPasskeySignInBusyOfAClientThatLeft ends a sign-in for a client that closed
// its connection while no place was free. Its challenge stays used, so that the
// client cannot wait in the lane again with it.
func TestPasskeySignInBusyOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	e, svc := newBusyEnv(t)
	cookie, body := e.goodFinish(t)

	e.leave(t, body, cookie)

	svc.busy = false

	want(t, "second end", e.post(t, signInFinishTarget, body, nil), http.StatusUnauthorized, errcode.MFASignInFailed)

	if svc.ends != 1 {
		t.Errorf("ends that reached the service = %d, want 1", svc.ends)
	}
}

// TestPasskeySignInSlowedStarts sends many starts over the budget. Each one gets
// its options, and they make one audit entry for each address.
func TestPasskeySignInSlowedStarts(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	e.begins.slow = true
	mark := lastSequence(serverEntries(t, e.f.store))

	e.sendMany(t, signInBeginTarget, "", http.StatusOK, "")

	if n := len(entriesAfter(serverEntries(t, e.f.store), mark)); n != 2 {
		t.Errorf("entries = %d, want one for each of the 2 addresses", n)
	}
}

// TestPasskeySignInFailuresOverTheBudgetShareAnEntry sends bad responses and bad
// bodies with a good challenge from an address with a spent failure budget. Each
// one gets the answer of its check, and those of one kind make one audit entry. A
// sign-in from the same address passes.
func TestPasskeySignInFailuresOverTheBudgetShareAnEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		send func(t *testing.T, e *passkeySignInEnv)
		name string
	}{
		{
			name: "bad response",
			send: func(t *testing.T, e *passkeySignInEnv) {
				t.Helper()
				want(t, "bad response", e.signIn(t, e.lena, "", nil, badSignature), http.StatusUnauthorized,
					errcode.MFASignInFailed)
			},
		},
		{
			name: "bad body",
			send: func(t *testing.T, e *passkeySignInEnv) {
				t.Helper()
				e.begin(t)
				want(t, "bad body", e.post(t, signInFinishTarget, "[]", nil), http.StatusBadRequest, "")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newPasskeySignInEnv(t)
			e.failures.refuse = true
			mark := lastSequence(serverEntries(t, e.f.store))

			for range 10 {
				tc.send(t, e)
			}

			fresh := entriesAfter(serverEntries(t, e.f.store), mark)
			if len(fresh) != 1 || e.freeRefusals(t, mark, "no failure budget left") != 1 {
				t.Errorf("entries = %+v, want one for all the refusals", fresh)
			}

			signedIn(t, "break-glass sign-in", e.signIn(t, e.ana, breakGlassReasonText, nil, nil))
		})
	}
}

// credentialIDs returns the texts in which an answer could hold the credential
// ID of cred.
func credentialIDs(cred *webauthntest.Credential) []string {
	return []string{
		string(cred.ID), hex.EncodeToString(cred.ID), base64.RawURLEncoding.EncodeToString(cred.ID),
		base64.RawStdEncoding.EncodeToString(cred.ID),
	}
}

// wantNoCredential fails the test when the answer rec holds the credential ID of
// the break-glass account.
func (e *passkeySignInEnv) wantNoCredential(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()

	answer := fmt.Sprint(rec.Header()) + rec.Body.String()

	for _, id := range credentialIDs(e.ana) {
		if strings.Contains(answer, id) {
			t.Errorf("%s: the answer holds the credential ID of the break-glass account: %s", what, answer)
		}
	}
}

// TestNoPublicRouteNamesABreakGlassCredential calls each route for a caller who
// has not signed in. With a break-glass account in the store, no answer holds
// its credential ID: a caller who knows it could fill the lane of the
// break-glass accounts. The same is true for a refused end of the sign-in.
func TestNoPublicRouteNamesABreakGlassCredential(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	calls := 0

	for _, route := range e.f.handler.Routes() {
		if route.Scope != apiserver.ScopePublic {
			continue
		}

		calls++
		path := strings.NewReplacer("{", "", "}", "", "...", "").Replace(route.Path)

		for _, body := range []string{"", "{}", `{"userName":"ana","person":"prn-ana","principalId":"prn-ana"}`} {
			req := httptest.NewRequestWithContext(t.Context(), route.Method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")

			rec := httptest.NewRecorder()
			e.f.handler.ServeHTTP(rec, req)
			e.wantNoCredential(t, route.Method+" "+path, rec)
		}
	}

	if calls < 2 {
		t.Fatalf("public routes = %d, want the 2 routes of the passkey sign-in at least", calls)
	}

	for _, refuse := range []bool{false, true} {
		e.failures.refuse = refuse
		rec := e.signIn(t, e.ana, "", nil, badSignature)

		want(t, "bad response", rec, http.StatusUnauthorized, errcode.MFASignInFailed)
		e.wantNoCredential(t, "bad response", rec)
	}
}

// TestSettingsShowTheSignInProtection reads the settings of the installation. The
// answer holds the peer of the last untrusted forwarder, the trusted proxies
// and the limits, and a PATCH answer holds none of them.
func TestSettingsShowTheSignInProtection(t *testing.T) {
	t.Parallel()

	e := newSettingsEnv(t, nil)

	first := e.do(t, getCall(settingsURL))
	wantSettingsStatus(t, first, http.StatusOK)

	if !strings.Contains(first.body, `"clientAddress":null`) ||
		!strings.Contains(first.body, `"passkeySignInLimits":null`) {
		t.Fatalf("settings of a server with no limits = %s, want null for both", first.body)
	}

	at := time.Date(2026, time.November, 6, 12, 0, 0, 0, time.UTC)

	e.h.SetSignInProtection(&apiserver.SignInProtection{
		LastUntrustedForwarder: func() (netip.Addr, time.Time, bool) { return netip.MustParseAddr("10.0.0.5"), at, true },
		TrustedProxyHeader:     "x-forwarded-for",
		TrustedProxies:         []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")},
		Passkey: &apiserver.PasskeyLimits{
			StartRefill: 2 * time.Second, StartDelay: time.Second, FailureWindow: 15 * time.Minute,
			CheckWait: 5 * time.Second, Starts: 30, Failures: 20, CommonPlaces: 4, BreakGlassPlaces: 1,
			LookupsPerAddress: 8, Lookups: 16, WaitingPerAddress: 1000,
			Waiting: 4000, BreakGlassReload: time.Minute, UsedChallenges: 10000,
		},
	})

	got := e.do(t, getCall(settingsURL))
	wantSettingsStatus(t, got, http.StatusOK)

	for _, part := range []string{
		`"clientAddress":{"untrustedForwarder":{"lastSeenAt":"2026-11-06T12:00:00Z","peer":"10.0.0.5"},` +
			`"trustedProxyHeader":"x-forwarded-for","trustedProxies":["10.1.0.0/16"]}`,
		`"passkeySignInLimits":{"starts":30,"startRefillSeconds":2,"startDelaySeconds":1,"failures":20,` +
			`"failureWindowSeconds":900,"lookupsAtOnce":8,"lookupsAtOnceOfServer":16,` +
			`"waitingFinishes":1000,"waitingFinishesOfServer":4000,"breakGlassReloadSeconds":60,"checksAtOnceOfServer":4,` +
			`"breakGlassChecksAtOnceOfServer":1,"checkWaitSeconds":5,"usedChallengesOfServer":10000}`,
	} {
		if !strings.Contains(got.body, part) {
			t.Errorf("settings = %s, want %s", got.body, part)
		}
	}

	changed := e.patch(t, settingsURL, got.header.Get("ETag"), `{"test.label":"blue"}`)
	wantSettingsStatus(t, changed, http.StatusOK)

	if strings.Contains(changed.body, "clientAddress") {
		t.Errorf("answer to a PATCH = %s, want the settings only", changed.body)
	}
}

// TestKnownBreakGlassPasskeyLooksLikeAnother ends a sign-in of a break-glass
// account with a wrong signature, on a service that knows its passkey and on one
// that does not. The answers and the audit causes are the same, so the queue of
// the known passkeys tells a caller nothing.
func TestKnownBreakGlassPasskeyLooksLikeAnother(t *testing.T) {
	t.Parallel()

	answers := make([]string, 0, 2)

	for _, known := range []bool{true, false} {
		e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, st *sqlite.Store) {
			if !known {
				in.PasskeySignIn = newRoutePasskeys(t, st)
			}
		})
		mark := lastSequence(serverEntries(t, e.f.store))
		rec := e.signIn(t, e.ana, breakGlassReasonText, nil, badSignature)
		want(t, "wrong signature", rec, http.StatusUnauthorized, errcode.MFASignInFailed)

		header := rec.Header().Clone()
		header.Del("X-Request-ID")
		answers = append(answers, fmt.Sprint(rec.Body.String(), header, e.causeOf(t, mark)))
	}

	if answers[0] != answers[1] {
		t.Errorf("known passkey: %s\nother passkey: %s", answers[0], answers[1])
	}
}

// TestPasskeySignInBodyLimit ends a sign-in with a body that is a little larger
// than the limit. The answer names the limit, and nothing waits for a check.
func TestPasskeySignInBodyLimit(t *testing.T) {
	t.Parallel()

	e, svc := newBusyEnv(t)
	_, body := e.goodFinish(t)
	pad := func(size int) string { return body + strings.Repeat(" ", size-len(body)) }

	rec := e.post(t, signInFinishTarget, pad(apiserver.MaxSignInBodyForTest+1), nil)
	want(t, "body over the limit", rec, http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge)

	limit := strconv.Itoa(apiserver.MaxSignInBodyForTest)
	if !strings.Contains(rec.Body.String(), limit) || svc.ends != 0 {
		t.Errorf("answer = %s, ends = %d, want the limit %s and 0", rec.Body, svc.ends, limit)
	}

	svc.busy = false
	_, body = e.goodFinish(t)

	signedIn(t, "body at the limit", e.post(t, signInFinishTarget, pad(apiserver.MaxSignInBodyForTest), nil))
}
