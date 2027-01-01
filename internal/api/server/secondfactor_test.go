package server_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	secondFactorTarget  = "/api/dustpan/v1/sign-in/second-factor"
	secondFactorPasskey = secondFactorTarget + "/passkey-options"
	secondFactorBody    = `{"method":"totp","code":"123456"}`
)

// errGateBroken is an error of the gate that the handler does not know.
var errGateBroken = errors.New("the gate is broken")

// fakeSecondFactor is a gate that answers err, or a session. It keeps the
// cookie and the answer of each call.
type fakeSecondFactor struct {
	store   *sqlite.Store
	now     func() time.Time
	mu      sync.Mutex
	err     error
	factor  mfasvc.SecondFactor
	cookies []string
	answers []mfasvc.FactorAnswer
}

func (f *fakeSecondFactor) PendingBinding(context.Context, audit.Entry, string) (mfasvc.Binding, error) {
	return mfasvc.Binding{PersonID: "prn-1", PendingID: "psi-1"}, f.err
}

func (f *fakeSecondFactor) PasskeyBinding(context.Context, audit.Entry, string) (mfasvc.Binding, error) {
	return mfasvc.Binding{PersonID: "prn-1", PendingID: "psi-1"}, f.err
}

func (f *fakeSecondFactor) PasskeyOptions(
	ctx context.Context, _ audit.Entry, cookie string, spend func(context.Context) error,
) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.cookies = append(f.cookies, cookie)

	if f.err != nil {
		return nil, f.err
	}

	if err := spend(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", mfasvc.ErrNotRecorded, err)
	}

	if f.store != nil {
		now := f.now()
		err := f.store.CreateChallenge(ctx, mfa.Challenge{
			Kind: mfa.CeremonySecondFactor, CreatedAt: now, ExpiresAt: mfa.ChallengeExpiry(now),
			PersonID: "prn-1", PendingID: "psi-1", SessionID: "",
		}, mfa.DigestOf([]byte("test-challenge")))
		if err != nil {
			return nil, fmt.Errorf("create challenge: %w", err)
		}
	}

	return []byte(`{"publicKey":{}}`), nil
}

func (f *fakeSecondFactor) Finish(
	_ context.Context, _ audit.Entry, cookie string, answer *mfasvc.FactorAnswer,
) (mfasvc.SecondFactorSignIn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.cookies = append(f.cookies, cookie)
	f.answers = append(f.answers, *answer)

	var in mfasvc.SecondFactorSignIn

	if f.err != nil {
		return in, f.err
	}

	secret, err := session.NewSecret()
	if err != nil {
		return in, fmt.Errorf("new secret: %w", err)
	}

	in.Secret, in.Factor, in.Method = secret, f.factor, mfa.FirstPassword
	in.Session.Generation = 1
	in.Session.ID, in.Session.PrincipalID, in.Session.Provider = "ses-1", "prn-1", session.LocalProviderID
	in.Session.CreatedAt, in.Session.LastSeenAt, in.Session.AuthTime = f.now(), f.now(), f.now()

	return in, nil
}

func (f *fakeSecondFactor) HasFactor(context.Context, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return true, f.err
}

// calls is the count of the calls that got past the checks of the handler.
func (f *fakeSecondFactor) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.cookies)
}

// secondFactorEnv is a handler over a fake gate.
type secondFactorEnv struct {
	accessFixture

	gate   *fakeSecondFactor
	begins *fakeLimiter
	sealer session.Sealer
}

func newSecondFactorEnv(t *testing.T, err error) secondFactorEnv {
	t.Helper()

	gate := &fakeSecondFactor{
		store: nil, mu: sync.Mutex{}, err: err, factor: mfasvc.SecondFactorTOTP, cookies: nil, answers: nil, now: nil,
	}
	begins := newPasskeyLimiter()

	var sealer session.Sealer

	f := newAccessFixtureSignIn(t, func(st *sqlite.Store) auditStore { return st }, nil,
		func(in *apiserver.SignIn, _ *sqlite.Store) {
			in.SecondFactor = gate
			in.SecondFactorBeginLimiter = begins
			in.PasskeyBeginLimiter = newPasskeyLimiter()
			in.PasskeyLimiter = newPasskeyLimiter()
			sealer = in.Sealer
		})

	gate.now = f.sessions.Now

	return secondFactorEnv{accessFixture: f, gate: gate, begins: begins, sealer: sealer}
}

// send posts body to target with a pending cookie from origin.
func (e secondFactorEnv) send(t *testing.T, target, origin, body string) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(body))
	// The start of a passkey ceremony has no body, so a client sends no media
	// type.
	if target != secondFactorPasskey {
		r.Header.Set("Content-Type", "application/json")
	}

	r.Header.Set("Origin", origin)
	r.Header.Set("Cookie", session.PendingCookie+"=sealed")

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, r)

	return rec
}

// denied counts the denials of the server scope.
func (e secondFactorEnv) denied(t *testing.T) int {
	t.Helper()

	n := 0

	entries := serverEntries(t, e.store)
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied {
			n++
		}
	}

	return n
}

// wantNoSession fails unless rec has status, code and no cookie.
func wantNoSession(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if rec.Code != status || errorCodeOf(t, rec.Body.String()) != code || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("answer = %d %s with the cookies %v, want %d %s and no cookie",
			rec.Code, rec.Body.String(), rec.Result().Cookies(), status, code)
	}
}

// TestSecondFactorBudget checks what each answer of the gate costs on both
// routes. A refusal spends one unit. A store that cannot answer spends none.
func TestSecondFactorBudget(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err    error
		code   string
		status int
		spent  int
	}{
		"refused":     {mfasvc.ErrSecondFactorFailed, "mfa.second-factor-failed", http.StatusUnauthorized, 1},
		"unknown":     {errGateBroken, "mfa.second-factor-failed", http.StatusUnauthorized, 1},
		"unavailable": {mfa.ErrUnavailable, "mfa.unavailable", http.StatusServiceUnavailable, 0},
	} {
		for _, target := range []string{secondFactorTarget, secondFactorPasskey} {
			t.Run(name+" "+target, func(t *testing.T) {
				t.Parallel()

				e := newSecondFactorEnv(t, tc.err)

				wantNoSession(t, e.send(t, target, signInBase, secondFactorBody), tc.status, tc.code)

				if got := e.passwords.count(); got != tc.spent {
					t.Errorf("spent %d units of the password budget, want %d", got, tc.spent)
				}
			})
		}
	}
}

// TestSecondFactorOutageIsNoFlood sends cookies while the keys cannot be read. The
// answer is 503, no unit goes, and only one audit entry comes in a minute.
func TestSecondFactorOutageIsNoFlood(t *testing.T) {
	t.Parallel()

	for _, target := range []string{secondFactorTarget, secondFactorPasskey} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			e := newSecondFactorEnv(t, fmt.Errorf("%w: %w", mfasvc.ErrNotRecorded, mfa.ErrUnavailable))
			before := e.denied(t)

			for range 3 {
				wantNoSession(t, e.send(t, target, signInBase, secondFactorBody),
					http.StatusServiceUnavailable, "mfa.unavailable")
			}

			if got := e.denied(t) - before; got != 1 || e.passwords.count() != 0 {
				t.Errorf("%d new denials and %d password units, want 1 and none", got, e.passwords.count())
			}
		})
	}
}

// TestSecondFactorStopsBeforeTheGate sends good requests that a check of the
// handler refuses. The gate gets no call.
func TestSecondFactorStopsBeforeTheGate(t *testing.T) {
	t.Parallel()

	for _, target := range []string{secondFactorTarget, secondFactorPasskey} {
		t.Run("budget spent "+target, func(t *testing.T) {
			t.Parallel()

			e := newSecondFactorEnv(t, nil)
			e.passwords.mu.Lock()
			e.passwords.refuse = true
			e.passwords.mu.Unlock()

			if rec := e.send(t, target, signInBase, secondFactorBody); rec.Code != http.StatusTooManyRequests ||
				e.gate.calls() != 0 {
				t.Fatalf("answer = %d with %d gate calls, want 429 and none", rec.Code, e.gate.calls())
			}
		})

		t.Run("another site "+target, func(t *testing.T) {
			t.Parallel()

			e := newSecondFactorEnv(t, nil)
			before := e.denied(t)

			rec := e.send(t, target, "https://evil.example", secondFactorBody)
			wantNoSession(t, rec, http.StatusForbidden, "sign-in.other-site")

			if e.gate.calls() != 0 || e.passwords.count() != 0 || e.denied(t) != before+1 {
				t.Fatalf("%d gate calls, %d units, %d new denials; want none, none and 1",
					e.gate.calls(), e.passwords.count(), e.denied(t)-before)
			}
		})
	}

	t.Run("hostile body", func(t *testing.T) {
		t.Parallel()

		e := newSecondFactorEnv(t, nil)
		before := e.denied(t)

		rec := e.send(t, secondFactorTarget, signInBase, `{"method":"totp","code":"123456","response":{}}`)
		wantNoSession(t, rec, http.StatusUnauthorized, "mfa.second-factor-failed")

		if e.gate.calls() != 0 || e.passwords.count() != 1 || e.denied(t) != before+1 {
			t.Fatalf("%d gate calls, %d units, %d new denials; want none, 1 and 1",
				e.gate.calls(), e.passwords.count(), e.denied(t)-before)
		}
	})
}

// TestSecondFactorStartsOverTheBudget starts a passkey as a second factor over the
// budget. The answer is 429.
func TestSecondFactorStartsOverTheBudget(t *testing.T) {
	t.Parallel()

	e := newSecondFactorEnv(t, nil)
	e.begins.mu.Lock()
	e.begins.refuse = true
	e.begins.mu.Unlock()

	before := e.denied(t)

	// The start over the budget writes one entry, and the next ones in the same
	// minute write none. No start spends the password budget.
	for range 3 {
		wantNoSession(t, e.send(t, secondFactorPasskey, signInBase, ""),
			http.StatusTooManyRequests, "auth.rate-limited")
	}

	if got := e.denied(t) - before; got != 1 || e.passwords.count() != 0 {
		t.Fatalf("%d new denials and %d password units, want 1 and none", got, e.passwords.count())
	}
}

// closingBody is a request body whose client closes its connection after it.
type closingBody struct {
	io.Reader

	closed context.CancelFunc
}

func (b closingBody) Read(p []byte) (int, error) {
	b.closed()

	n, err := b.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}

	if err != nil {
		return n, fmt.Errorf("read the body: %w", err)
	}

	return n, nil
}

// TestClosedConnectionKeepsTheBodyDenial checks that a client cannot hide a bad
// body from the audit log with a closed connection.
func TestClosedConnectionKeepsTheBodyDenial(t *testing.T) {
	t.Parallel()

	e := newSecondFactorEnv(t, nil)
	before := e.denied(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r := httptest.NewRequestWithContext(ctx, http.MethodPost, secondFactorTarget,
		closingBody{Reader: strings.NewReader(`{"method":1}`), closed: cancel})
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", signInBase)
	r.Header.Set("Cookie", session.PendingCookie+"=sealed")

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, r)

	if e.gate.calls() != 0 || e.denied(t) != before+1 {
		t.Fatalf("%d gate calls, %d new denials; want none and 1", e.gate.calls(), e.denied(t)-before)
	}
}

// TestSecondFactorPasskeyOptions checks the good start of a ceremony: the
// options, no session, and one unit of the budget of the starts.
func TestSecondFactorPasskeyOptions(t *testing.T) {
	t.Parallel()

	e := newSecondFactorEnv(t, nil)

	rec := e.send(t, secondFactorPasskey, signInBase, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "publicKey") ||
		len(rec.Result().Cookies()) != 0 || e.gate.cookies[0] != "sealed" {
		t.Fatalf("answer = %d %s, cookies %v", rec.Code, rec.Body.String(), rec.Result().Cookies())
	}

	if e.begins.count() != 1 || e.passwords.count() != 0 {
		t.Errorf("spent %d starts and %d failures, want 1 and 0", e.begins.count(), e.passwords.count())
	}
}

// TestSecondFactorSetsTheSession checks the good answer, and that a recovery
// code gives no fresh step.
func TestSecondFactorSetsTheSession(t *testing.T) {
	t.Parallel()

	for factor, step := range map[mfasvc.SecondFactor]bool{
		mfasvc.SecondFactorTOTP: true, mfasvc.SecondFactorPasskey: true, mfasvc.SecondFactorRecoveryCode: false,
	} {
		t.Run(string(factor), func(t *testing.T) {
			t.Parallel()

			e := newSecondFactorEnv(t, nil)
			e.gate.factor = factor

			rec := e.send(t, secondFactorTarget, signInBase, secondFactorBody)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("answer = %d %s, want 204", rec.Code, rec.Body.String())
			}

			if got := e.checkCookies(t, rec); got != step {
				t.Errorf("fresh step = %t, want %t", got, step)
			}

			if got := e.gate.answers[0]; got.Method != mfasvc.SecondFactorTOTP || got.Code != "123456" {
				t.Errorf("answer to the gate = %+v", got)
			}
		})
	}
}

// checkCookies fails unless rec sets the session cookie, deletes
// the pending cookie. It reports whether the access cookie has a fresh step.
func (e secondFactorEnv) checkCookies(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()

	var signedIn, deleted, access, step bool

	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case session.PendingCookie:
			deleted = c.MaxAge < 0 && c.Value == ""
		case session.AccessCookie:
			claims, err := e.sealer.OpenAccess(t.Context(), c.Value, e.sessions.Now())
			if err != nil {
				t.Fatalf("open the access cookie: %v", err)
			}

			access = claims.Generation == 1
			step = !claims.FreshAt.IsZero()
		default:
			signedIn = signedIn || c.Value != ""
		}
	}

	// The sealer makes no access cookie for a session with the generation 0.
	if !access {
		t.Error("want an access cookie with the stored session generation")
	}

	if !signedIn || !deleted {
		t.Errorf("session cookie set %t, pending cookie deleted %t; want both", signedIn, deleted)
	}

	return step
}

// TestClosedConnectionKeepsThePasskeyBodyDenial checks the same for the finish
// of a passkey sign-in.
func TestClosedConnectionKeepsThePasskeyBodyDenial(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)
	mark := lastSequence(serverEntries(t, e.f.store))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r := httptest.NewRequestWithContext(ctx, http.MethodPost, signInFinishTarget,
		closingBody{Reader: strings.NewReader(`{"response":1}`), closed: cancel})
	r.Header.Set("Content-Type", "application/json")

	e.f.handler.ServeHTTP(httptest.NewRecorder(), r)

	if fresh := entriesAfter(serverEntries(t, e.f.store), mark); !hasRefusal(fresh) {
		t.Fatalf("entries after the refusal = %+v, want a refusal entry", fresh)
	}
}

// TestKeyedSecondFactorPasskey checks a real challenge write and its replay record.
func TestKeyedSecondFactorPasskey(t *testing.T) {
	t.Parallel()

	e := newSecondFactorEnv(t, nil)
	e.gate.store = e.store
	send := func(key string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, secondFactorPasskey, nil)
		r.Header.Set("Origin", signInBase)
		r.Header.Set("Cookie", session.PendingCookie+"=sealed")
		r.Header.Set("Idempotency-Key", key)
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, r)
		return rec
	}

	if rec := send(""); rec.Code != http.StatusBadRequest || e.gate.calls() != 0 {
		t.Fatalf("invalid key: %d %s", rec.Code, rec.Body)
	}
	if rec := send("one"); rec.Code != http.StatusOK {
		t.Fatalf("first: %d %s", rec.Code, rec.Body)
	}
	rec := send("one")
	if rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "request.idempotency-key-replayed-secret") ||
		strings.Contains(rec.Body.String(), "publicKey") || e.gate.calls() != 1 {
		t.Fatalf("replay: %d %s, %d calls", rec.Code, rec.Body, e.gate.calls())
	}

	if got := e.begins.count(); got != 1 {
		t.Fatalf("replay spent another start: %d starts, want one", got)
	}

	e.gate.err = errGateBroken
	if rec := send("one"); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "publicKey") {
		t.Fatalf("lost authority: %d %s", rec.Code, rec.Body)
	}
}
