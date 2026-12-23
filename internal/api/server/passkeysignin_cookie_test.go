package server_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/session"
)

// goodFinish starts a sign-in of the local user, and returns its cookie and the
// body of a good end.
func (e *passkeySignInEnv) goodFinish(t *testing.T) (*http.Cookie, string) {
	t.Helper()

	response, err := e.auth.Assert(e.lena, webauthntest.For(e.begin(t)))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	return e.cookie, signInFinishBody(t, response, "")
}

// causeOf returns the cause of the newest refusal of the route after mark.
func (e *passkeySignInEnv) causeOf(t *testing.T, mark int64) string {
	t.Helper()

	fresh := entriesAfter(serverEntries(t, e.f.store), mark)
	for i := range fresh {
		if fresh[i].Action == "passkey.sign-in-refused" && fresh[i].Outcome == audit.OutcomeDenied &&
			fresh[i].Kind == audit.KindSecurity {
			return changeNew(&fresh[i], "cause")
		}
	}

	return ""
}

// freeRefusals returns how many entries after mark hold the refusal reason of
// the limiter of the refusals.
func (e *passkeySignInEnv) freeRefusals(t *testing.T, mark int64, reason string) int {
	t.Helper()

	n := 0

	fresh := entriesAfter(serverEntries(t, e.f.store), mark)
	for i := range fresh {
		if fresh[i].Action == "passkey.sign-in-refused" && fresh[i].Outcome == audit.OutcomeDenied &&
			fresh[i].Subject == "sign-in:passkey" && strings.Contains(fresh[i].Reason, reason) {
			n++
		}
	}

	return n
}

// wantExpired fails the test unless rec deletes the challenge cookie.
func wantExpired(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()

	c := challengeCookieOf(t, rec)
	if c.Value != "" || c.MaxAge >= 0 || c.Path != "/" || !c.Secure {
		t.Errorf("%s: challenge cookie = %+v, want a deletion", what, c)
	}
}

// TestPasskeySignInChallengeCookie checks the attributes of the cookie of a
// start, that no cache keeps the answer, and that a start and a failed end
// write no row.
func TestPasskeySignInChallengeCookie(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	mark := lastSequence(serverEntries(t, e.f.store))

	rec := e.post(t, signInBeginTarget, "", nil)
	want(t, "begin", rec, http.StatusOK, "")

	c := challengeCookieOf(t, rec)
	checkChallengeCookie(t, c)

	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	challenge, err := webauthntest.ChallengeOf(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}

	claims, err := e.ring.StateSealer().OpenChallenge(t.Context(), c.Value, e.f.sessions.Now())
	if err != nil || !bytes.Equal(claims.Challenge[:], challenge) || claims.Kind != string(mfa.CeremonySignIn) {
		t.Fatalf("sealed claims = %+v, %v, want the challenge of the options", claims, err)
	}

	if fresh := entriesAfter(serverEntries(t, e.f.store), mark); len(fresh) != 0 {
		t.Errorf("entries of a start = %+v, want none", fresh)
	}

	_, err = e.f.store.TakeChallenge(t.Context(), mfa.DigestOf(challenge), e.f.sessions.Now())
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Errorf("take of the challenge: err = %v, want ErrNotFound: a start stores no row", err)
	}
}

// checkChallengeCookie checks the attributes of the cookie of a start.
func checkChallengeCookie(t *testing.T, c *http.Cookie) {
	t.Helper()

	if !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" ||
		c.SameSite != http.SameSiteStrictMode || c.MaxAge != int(mfa.ChallengeLifetime/time.Second) {
		t.Errorf("challenge cookie = %+v, want __Host-, Secure, HttpOnly, Strict and the life of a ceremony", c)
	}
}

// resealed returns the cookie of e with the change of its claims, sealed with
// the ring to.
func (e *passkeySignInEnv) resealed(
	t *testing.T, to *sessionkeysvc.Ring, change func(c *signinchallenge.Claims),
) string {
	t.Helper()

	c, err := e.ring.StateSealer().OpenChallenge(t.Context(), e.cookie.Value, e.f.sessions.Now())
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	change(&c)

	v, err := to.StateSealer().SealChallenge(t.Context(), c)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	return v
}

// badCookieCase is a cookie that the server refuses. An empty cause means that
// the service refuses it, with the cause in its own entry.
type badCookieCase struct {
	value func(t *testing.T, e *passkeySignInEnv) string
	name  string
	cause string
	// usesUp says that the refused end used the challenge up.
	usesUp bool
}

// TestPasskeySignInRefusesABadCookie sends a good response with a cookie that
// the server must refuse. Each one gets the text of a failed sign-in, one
// failure of the address, a security entry with its cause, no session and a
// deletion of the cookie. The right cookie then still works, unless the server
// opened a cookie with the same challenge: a challenge gives one try.
func TestPasskeySignInRefusesABadCookie(t *testing.T) {
	t.Parallel()

	cases := []badCookieCase{
		{name: "missing", cause: "no challenge cookie", usesUp: false, value: nil},
		{
			name: "empty", cause: "challenge cookie not valid", usesUp: false,
			value: func(*testing.T, *passkeySignInEnv) string { return "" },
		},
		{
			name: "changed", cause: "challenge cookie not valid", usesUp: false,
			value: func(_ *testing.T, e *passkeySignInEnv) string {
				v := []byte(e.cookie.Value)
				i := len(v) - 10
				v[i] = map[bool]byte{true: 'B', false: 'A'}[v[i] == 'A']

				return string(v)
			},
		},
		{
			name: "another key ring", cause: "challenge cookie not valid", usesUp: false,
			value: func(t *testing.T, e *passkeySignInEnv) string {
				t.Helper()

				return e.resealed(t, testRing(), func(*signinchallenge.Claims) {})
			},
		},
		{
			name: "expired", cause: "challenge expired", usesUp: false,
			value: func(t *testing.T, e *passkeySignInEnv) string {
				t.Helper()

				return e.resealed(t, e.ring, func(c *signinchallenge.Claims) {
					c.CreatedAt = c.CreatedAt.Add(-mfa.ChallengeLifetime)
					c.ExpiresAt = c.ExpiresAt.Add(-mfa.ChallengeLifetime)
				})
			},
		},
		{
			name: "another purpose", cause: "challenge cookie not valid", usesUp: false,
			value: func(t *testing.T, e *passkeySignInEnv) string {
				t.Helper()

				v, err := e.ring.StateSealer().SealNonce(t.Context(), e.f.sessions.Now())
				if err != nil {
					t.Fatalf("seal a nonce: %v", err)
				}

				return v
			},
		},
		{
			name: "another kind of ceremony", cause: "", usesUp: true,
			value: func(t *testing.T, e *passkeySignInEnv) string {
				t.Helper()

				return e.resealed(t, e.ring, func(c *signinchallenge.Claims) { c.Kind = string(mfa.CeremonyFresh) })
			},
		},
		{
			name: "of another start", cause: "", usesUp: false,
			value: func(t *testing.T, e *passkeySignInEnv) string {
				t.Helper()

				return challengeCookieOf(t, e.post(t, signInBeginTarget, "", nil)).Value
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkBadCookie(t, &tc)
		})
	}
}

// checkBadCookie sends a good response with the cookie of tc, and then with its
// right cookie.
func checkBadCookie(t *testing.T, tc *badCookieCase) {
	t.Helper()

	e := newPasskeySignInEnv(t)
	good, body := e.goodFinish(t)
	bad := (*http.Cookie)(nil)

	if tc.value != nil {
		bad = &http.Cookie{
			Name: signinchallenge.Cookie, Value: tc.value(t, e), Secure: true, HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		}
	}

	e.cookie = bad
	mark := lastSequence(serverEntries(t, e.f.store))
	rec := e.post(t, signInFinishTarget, body, nil)

	want(t, tc.name, rec, http.StatusUnauthorized, errcode.MFASignInFailed)
	noSession(t, tc.name, rec)
	wantExpired(t, tc.name, rec)

	if e.failures.count() != 1 {
		t.Errorf("failures = %d, want 1", e.failures.count())
	}

	if got := e.causeOf(t, mark); got != tc.cause {
		t.Errorf("cause = %q, want %q", got, tc.cause)
	}

	if fresh := entriesAfter(serverEntries(t, e.f.store), mark); !hasRefusal(fresh) {
		t.Errorf("entries = %+v, want a refusal", fresh)
	}

	e.cookie = good
	rec = e.post(t, signInFinishTarget, body, nil)

	if tc.usesUp {
		want(t, "the right cookie of a used challenge", rec, http.StatusUnauthorized, errcode.MFASignInFailed)

		return
	}

	signedIn(t, "the right cookie after the refusal", rec)
}

// TestPasskeySignInDeletesTheCookie checks that an end deletes the cookie of
// the browser after a good and after a failed response, and that a request that
// is refused before the end leaves it: a page of another site stops no open
// sign-in.
func TestPasskeySignInDeletesTheCookie(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)

	keeps := func(what string, rec *httptest.ResponseRecorder, status int) {
		t.Helper()

		if rec.Code != status || strings.Contains(rec.Header().Get("Set-Cookie"), signinchallenge.Cookie) {
			t.Errorf(
				"%s: status %d, cookies %q, want %d and no cookie",
				what,
				rec.Code,
				rec.Header()["Set-Cookie"],
				status,
			)
		}
	}

	_, body := e.goodFinish(t)

	keeps("end from another site",
		e.post(t, signInFinishTarget, body, http.Header{"Origin": {evilOrigin}}), http.StatusUnauthorized)
	keeps("start from another site",
		e.post(t, signInBeginTarget, "", http.Header{"Origin": {evilOrigin}}), http.StatusUnauthorized)

	good := e.post(t, signInFinishTarget, body, nil)
	signedIn(t, "sign-in", good)
	wantExpired(t, "sign-in", good)

	failed := e.signIn(t, e.lena, "", nil, badSignature)
	want(t, "failed sign-in", failed, http.StatusUnauthorized, errcode.MFASignInFailed)
	wantExpired(t, "failed sign-in", failed)
}

// TestPasskeySignInConcurrentEnds sends one good end many times at once, as a
// copied response would. Exactly one gets a session.
func TestPasskeySignInConcurrentEnds(t *testing.T) {
	t.Parallel()

	const tries = 8

	e := newPasskeySignInEnv(t)
	_, body := e.goodFinish(t)
	answers := make([]*httptest.ResponseRecorder, tries)

	var wg sync.WaitGroup

	for i := range tries {
		wg.Go(func() { answers[i] = e.post(t, signInFinishTarget, body, nil) })
	}

	wg.Wait()

	sessions := 0

	for _, rec := range answers {
		if rec.Code == http.StatusNoContent {
			sessions++

			continue
		}

		want(t, "the other ends", rec, http.StatusUnauthorized, errcode.MFASignInFailed)
		noSession(t, "the other ends", rec)
	}

	if sessions != 1 {
		t.Fatalf("sessions = %d, want 1", sessions)
	}
}

var errSealerDown = errors.New("key ring down")

// downSealer is a state sealer that cannot answer for the challenge cookie.
type downSealer struct {
	signinchallenge.Sealer

	seal bool
	open bool
}

func (s downSealer) SealChallenge(ctx context.Context, c signinchallenge.Claims) (string, error) {
	if s.seal {
		return "", errSealerDown
	}

	v, err := s.Sealer.SealChallenge(ctx, c)
	if err != nil {
		return "", fmt.Errorf("seal: %w", err)
	}

	return v, nil
}

func (s downSealer) OpenChallenge(
	ctx context.Context, raw string, now time.Time,
) (signinchallenge.Claims, error) {
	if s.open {
		return signinchallenge.Claims{}, errSealerDown
	}

	c, err := s.Sealer.OpenChallenge(ctx, raw, now)
	if err != nil {
		return c, fmt.Errorf("open: %w", err)
	}

	return c, nil
}

// TestPasskeySignInFailsClosedWithNoKeyRing checks that a start and an end
// answer 503 with an audit entry and no session when the key ring cannot
// answer, and that the outage counts as no failure of the address.
func TestPasskeySignInFailsClosedWithNoKeyRing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, target, cause string
		seal, open          bool
	}{
		{name: "start", target: signInBeginTarget, cause: "challenge cannot be sealed", seal: true, open: false},
		{name: "end", target: signInFinishTarget, cause: "", seal: false, open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, _ *sqlite.Store) {
				in.ChallengeSealer = downSealer{Sealer: in.ChallengeSealer, seal: tc.seal, open: tc.open}
			})
			body := ""

			if tc.open {
				_, body = e.goodFinish(t)
			}

			mark := lastSequence(serverEntries(t, e.f.store))
			rec := e.post(t, tc.target, body, nil)

			want(t, tc.name, rec, http.StatusServiceUnavailable, errcode.MFAUnavailable)
			noSession(t, tc.name, rec)

			if got := e.causeOf(t, mark); got != tc.cause || e.failures.count() != 0 {
				t.Errorf("cause = %q, failures = %d, want %q and 0", got, e.failures.count(), tc.cause)
			}
		})
	}
}

// TestPasskeySignInOutageIsNoFlood sends many ends while the key ring cannot
// answer. They spend no unit of a budget, so the limiter of the refusals
// bounds the entries: one for the address in the window.
func TestPasskeySignInOutageIsNoFlood(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, _ *sqlite.Store) {
		in.ChallengeSealer = downSealer{Sealer: in.ChallengeSealer, seal: false, open: true}
	})
	cookie, body := e.goodFinish(t)
	mark := lastSequence(serverEntries(t, e.f.store))

	for range 20 {
		e.cookie = cookie
		want(t, "end", e.post(t, signInFinishTarget, body, nil), http.StatusServiceUnavailable, errcode.MFAUnavailable)
	}

	n := len(entriesAfter(serverEntries(t, e.f.store), mark))
	if n != 1 || e.freeRefusals(t, mark, "challenge cookie cannot be opened") != 1 {
		t.Errorf("entries = %d, want 1", n)
	}
}

// downReplays is a replay store that cannot answer.
type downReplays struct{}

var errReplaysDown = errors.New("replay store down")

func (downReplays) UseTicket(context.Context, string, session.TicketDigest, time.Time, time.Time) error {
	return errReplaysDown
}

// TestPasskeySignInFailsClosedWithNoReplayStore checks that a good response
// gets 503, an audit entry and no session when nothing can record its use.
func TestPasskeySignInFailsClosedWithNoReplayStore(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnvWith(t, func(in *apiserver.SignIn, st *sqlite.Store) {
		rp, err := gowebauthn.New(relyingOrigin)
		if err != nil {
			t.Fatalf("relying party: %v", err)
		}

		svc, err := mfasvc.New(mfasvc.Config{
			Store:       st,
			Used:        downReplays{},
			Principals:  st,
			Lanes:       nil,
			RP:          rp,
			Audit:       st,
			Now:         nil,
			Log:         slog.New(slog.DiscardHandler),
			Authorizer:  nil,
			Reach:       nil,
			FreshWindow: nil,
		})
		if err != nil {
			t.Fatalf("passkey service: %v", err)
		}

		in.PasskeySignIn = svc
	})

	mark := lastSequence(serverEntries(t, e.f.store))
	rec := e.signIn(t, e.lena, "", nil, nil)

	want(t, "sign-in with no replay store", rec, http.StatusServiceUnavailable, errcode.MFAUnavailable)
	noSession(t, "sign-in with no replay store", rec)

	if fresh := entriesAfter(serverEntries(t, e.f.store), mark); !hasRefusal(fresh) {
		t.Errorf("entries = %+v, want a refusal", fresh)
	}
}
