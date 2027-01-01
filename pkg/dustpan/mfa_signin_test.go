package dustpan_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

const (
	pendingCookie    = "__Host-dustpan_pending"
	secondFactorPath = "/api/dustpan/v1/sign-in/second-factor"
)

// mfaServer is a started server with the local user alice, who has a password.
type mfaServer struct {
	localServer

	st     *sqlite.Store
	person string
}

// mfaNow is the fixed time of an mfaServer.
func mfaNow() time.Time { return time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC) }

func newMFAServer(t *testing.T, extra ...dustpan.Option) mfaServer {
	t.Helper()

	return newMFAServerWith(t, "", extra...)
}

// newMFAServerNextToSSO is newMFAServer next to an SSO provider, with the
// password sign-in set to on.
func newMFAServerNextToSSO(t *testing.T) mfaServer {
	t.Helper()

	return newMFAServerWith(t, `{"signIn.localPassword.enabled":"true"}`,
		dustpan.WithOIDCProvider(oidcProvider("corp")), dustpan.AllowMFALockout())
}

// newMFAServerWith is newMFAServer that changes the settings with patch, when
// it is not empty, before it makes alice.
func newMFAServerWith(t *testing.T, patch string, extra ...dustpan.Option) mfaServer {
	t.Helper()

	st, blobs, authn := requireServerPorts(t)
	opts := append(fullServerOptions(t, st, blobs, authn),
		localUserSettings(st), dustpan.WithPublicURL(localPublicURL), dustpan.WithClock(mfaNow),
		dustpan.WithTrustRules(st.TrustRules()), dustpan.WithIdempotencyStore(st.Idempotency(testWrapper(t))))

	srv, err := dustpan.NewServer(append(opts, extra...)...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	s := mfaServer{handler: startedHandler(t, srv), st: st, person: ""}

	if patch != "" {
		s.set(t, patch)
	}

	user := s.createLocalUser(t)
	redeemed := s.do(t, http.MethodPost, "/api/dustpan/v1/local-users/redeem",
		`{"oneTimeCode":"`+user.code+`","password":"`+localPassword+`"}`, anonymous())
	wantAnswer(t, "redeem", redeemed, http.StatusNoContent, "")

	p, err := st.GetPrincipalBySubject(t.Context(), user.subject)
	if err != nil {
		t.Fatalf("principal of alice: %v", err)
	}

	s.person = p.ID

	return s
}

// set changes settings with PATCH /api/dustpan/v1/settings.
func (s mfaServer) set(t *testing.T, patch string) {
	t.Helper()

	ts := httptest.NewServer(s.handler)
	defer ts.Close()

	_, etag := readSettings(t, ts.URL)
	if status, body := patchSettings(t, ts.URL, etag, patch); status != http.StatusOK {
		t.Fatalf("PATCH %s = %d: %s", patch, status, body)
	}
}

// entry returns an audit entry of a write of the test.
func (s mfaServer) entry(outcome audit.Outcome) audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject = mfaNow(), audit.ServerScope, "test"
	e.Action, e.Object, e.Channel = "test", "principal:"+s.person, audit.ChannelAPI
	e.Kind, e.Outcome = audit.KindChange, outcome

	return e
}

// enroll gives alice a TOTP factor, sealed with the key of the server, and
// recovery codes. No route enrolls them yet. It returns the TOTP secret.
func (s mfaServer) enroll(t *testing.T) []byte {
	t.Helper()

	secrets, err := secret.NewInstallationSecrets(secret.InstallationConfig{
		Keys: s.st, Wrapper: testWrapper(t), Now: mfaNow,
	})
	if err != nil {
		t.Fatalf("secrets: %v", err)
	}

	codes, err := totp.New(secrets)
	if err != nil {
		t.Fatalf("codes: %v", err)
	}

	key, err := totp.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}

	ref := stepup.TOTPRef{PersonID: s.person, ID: "tot-alice"}

	sealed, err := codes.Seal(t.Context(), ref, key)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	at := mfaNow()

	err = s.st.EnrollTOTP(t.Context(), stepup.TOTP{
		ID: ref.ID, PersonID: s.person, Sealed: sealed, Pending: true, PendingUntil: at.Add(time.Minute), LastStep: 0,
		Failures: 0, LockedUntil: time.Time{}, Disabled: false,
	}, s.entry(audit.OutcomeSuccess), s.entry(audit.OutcomeDenied))
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}

	_, err = s.st.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{TOTPRef: ref, Step: 1, At: at, Generation: 0},
		s.entry(audit.OutcomeSuccess),
		s.entry(audit.OutcomeDenied),
	)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}

	digests := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)
	for i := range mfa.RecoveryCodeCount {
		digests = append(digests, mfa.DigestOf([]byte("recovery-"+string(rune('a'+i)))))
	}

	err = s.st.ReplaceRecoveryCodes(
		t.Context(), s.person, digests, s.entry(audit.OutcomeSuccess), s.entry(audit.OutcomeDenied),
	)
	if err != nil {
		t.Fatalf("recovery codes: %v", err)
	}

	return key
}

func (s mfaServer) password(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()

	return s.do(t, http.MethodPost, "/api/dustpan/v1/sign-in/password",
		`{"userName":"alice","password":"`+localPassword+`"}`, anonymous())
}

// pending gives the password and returns the pending cookie. The answer has no
// session cookie and no access cookie.
func (s mfaServer) pending(t *testing.T, what string) string {
	t.Helper()

	rec := s.password(t)
	wantAnswer(t, what, rec, http.StatusAccepted, "")

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != pendingCookie || cookies[0].Value == "" {
		t.Fatalf("%s: cookies = %v, want the pending cookie only", what, cookies)
	}

	c := cookies[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge <= 0 ||
		c.MaxAge > int(mfa.PendingLifetime/time.Second) || rec.Body.Len() != 0 {
		t.Fatalf("%s: cookie = %+v with the body %q, want a strict cookie of the pending life", what, c, rec.Body)
	}

	return c.Value
}

// factor sends body with the pending cookie. change edits the request.
func (s mfaServer) factor(
	t *testing.T, cookie, body string, change func(r *http.Request),
) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, secondFactorPath, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", localPublicURL)

	if cookie != "" {
		r.Header.Set("Cookie", pendingCookie+"="+cookie)
	}

	if change != nil {
		change(r)
	}

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, r)

	return rec
}

// wantSession fails unless rec is a 204 with a session of alice and a deleted
// pending cookie.
func (s mfaServer) wantSession(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()

	wantAnswer(t, what, rec, http.StatusNoContent, "")

	if got := s.readSession(t, sessionOf(t, rec)).subject; !strings.HasPrefix(got, "local:") {
		t.Fatalf("%s: subject = %q", what, got)
	}

	for _, c := range rec.Result().Cookies() {
		if c.Name == pendingCookie && c.MaxAge < 0 {
			return
		}
	}

	t.Fatalf("%s: the pending cookie stays: %v", what, rec.Result().Cookies())
}

// denials counts the refusals in the audit log. The passkey service writes its
// own action for a refused passkey.
func (s mfaServer) denials(t *testing.T) int {
	t.Helper()

	listing, err := s.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	n := 0

	for i := range listing.Entries {
		if listing.Entries[i].Outcome == audit.OutcomeDenied {
			n++
		}
	}

	return n
}

// wantRefused fails unless rec is the one answer of a refused second factor,
// with no cookie and one denial entry since before.
func (s mfaServer) wantRefused(t *testing.T, what string, rec *httptest.ResponseRecorder, before int) {
	t.Helper()

	wantAnswer(t, what, rec, http.StatusUnauthorized, "mfa.second-factor-failed")

	var body struct {
		Message string `json:"message"`
	}

	const want = "The second factor is not valid. Run `opendustpan status` and sign in again."
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Message != want {
		t.Errorf("%s: message = %q (%v), want %q", what, body.Message, err, want)
	}

	s.wantDenial(t, what, rec, before)
}

func (s mfaServer) wantDenial(t *testing.T, what string, rec *httptest.ResponseRecorder, before int) {
	t.Helper()

	if len(rec.Result().Cookies()) != 0 {
		t.Errorf("%s: the answer sets %v", what, rec.Result().Cookies())
	}

	if got := s.denials(t) - before; got != 1 {
		t.Errorf("%s: %d denial entries, want 1", what, got)
	}
}

func totpBody(code string) string { return `{"method":"totp","code":"` + code + `"}` }

func recoveryBody(code string) string { return `{"method":"recovery-code","code":"` + code + `"}` }

// TestMfaLocalPasswordNeedsSecondFactor drives each row of the gate rule
// through the password route, with the settings of the settings route.
func TestMfaLocalPasswordNeedsSecondFactor(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t, dustpan.AllowMFALockout())

	wantAnswer(t, "MFA off", s.password(t), http.StatusNoContent, "")

	s.set(t, `{"mfa.enabled":true}`)
	wantAnswer(t, "MFA on, no factor", s.password(t), http.StatusNoContent, "")

	s.set(t, `{"mfa.requireForAll":true}`)
	s.pending(t, "required for all, no factor")

	s.set(t, `{"mfa.requireForAll":false}`)
	key := s.enroll(t)
	s.pending(t, "a factor")

	cookie := s.pending(t, "a factor, again")
	code := totp.Code(key, totp.StepOf(mfaNow()))
	s.wantSession(t, "TOTP", s.factor(t, cookie, totpBody(code), nil))

	// The code works once.
	before := s.denials(t)
	s.wantRefused(t, "used code", s.factor(t, cookie, totpBody(code), nil), before)

	before = s.denials(t)
	s.wantRefused(t, "replayed code", s.factor(t, s.pending(t, "replay"), totpBody(code), nil), before)

	s.wantSession(t, "recovery code", s.factor(t, s.pending(t, "recovery"), recoveryBody("recovery-a"), nil))

	before = s.denials(t)
	s.wantRefused(t, "used recovery code",
		s.factor(t, s.pending(t, "recovery again"), recoveryBody("recovery-a"), nil), before)
}

// TestSecondFactorAskedNextToSSO checks the password next to an SSO provider:
// refused while built-in MFA is off, pending while it is on.
func TestSecondFactorAskedNextToSSO(t *testing.T) {
	t.Parallel()

	s := newMFAServerNextToSSO(t)

	wantAnswer(t, "MFA off", s.password(t), http.StatusForbidden, "local-user.second-factor-required")

	s.set(t, `{"mfa.enabled":true}`)
	s.pending(t, "MFA on, no factor")

	key := s.enroll(t)
	cookie := s.pending(t, "MFA on, a factor")
	s.wantSession(t, "TOTP", s.factor(t, cookie, totpBody(totp.Code(key, totp.StepOf(mfaNow()))), nil))
}

// TestSecondFactorRequestChecks verifies that a refusal before the gate leaves the pending sign-in usable.
func TestSecondFactorRequestChecks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		header, value, code string
		status              int
	}{
		{"Origin", "https://evil.example", "sign-in.other-site", http.StatusForbidden},
		{"Content-Type", "text/plain", "request.content-type-unsupported", http.StatusUnsupportedMediaType},
	} {
		t.Run(tc.header, func(t *testing.T) {
			t.Parallel()

			s := newMFAServer(t)
			s.set(t, `{"mfa.enabled":true}`)
			s.enroll(t)

			held := s.pending(t, tc.header)
			good := recoveryBody("recovery-a")
			before := s.denials(t)
			rec := s.factor(t, held, good, func(r *http.Request) { r.Header.Set(tc.header, tc.value) })
			wantAnswer(t, tc.header, rec, tc.status, tc.code)
			s.wantDenial(t, tc.header, rec, before)
			s.wantSession(t, "the good factor after the refusal", s.factor(t, held, good, nil))
		})
	}
}

// TestSecondFactorRefusesHostileRequests sends each hostile request with a good
// pending cookie and, where it fits, a good recovery code. Each one gets the
// same answer and one denial entry, and the code stays good.
func TestSecondFactorRefusesHostileRequests(t *testing.T) {
	t.Parallel()

	good := recoveryBody("recovery-a")

	for name, tc := range map[string]struct {
		cookie func(good string) string
		body   string
	}{
		"no pending cookie":   {func(string) string { return "" }, good},
		"changed cookie":      {func(c string) string { return c[:len(c)-4] + "AAAA" }, good},
		"cookie of no server": {func(string) string { return "x" }, good},
		"unknown method":      {nil, `{"method":"sms","code":"recovery-a"}`},
		"no method":           {nil, `{"code":"recovery-a"}`},
		"field of another method": {
			nil, `{"method":"recovery-code","code":"recovery-a","response":{}}`,
		},
		"passkey start as method":  {nil, `{"method":"passkey-options"}`},
		"unknown field":            {nil, `{"method":"recovery-code","code":"recovery-a","person":"prn-x"}`},
		"two objects":              {nil, good + good},
		"not JSON":                 {nil, `method=recovery-code`},
		"too large":                {nil, recoveryBody(strings.Repeat("a", 1<<20))},
		"wrong recovery code":      {nil, recoveryBody("recovery-z")},
		"recovery code as TOTP":    {nil, totpBody("recovery-a")},
		"passkey with no ceremony": {nil, `{"method":"passkey","response":{"id":"x"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newMFAServer(t)
			s.set(t, `{"mfa.enabled":true}`)
			s.enroll(t)

			held := s.pending(t, name)

			sent := held
			if tc.cookie != nil {
				sent = tc.cookie(held)
			}

			before := s.denials(t)
			rec := s.factor(t, sent, tc.body, nil)
			s.wantRefused(t, name, rec, before)

			// The refusal used neither the pending sign-in nor the code.
			s.wantSession(t, "the good factor after the refusal", s.factor(t, held, good, nil))
		})
	}
}

// TestSecondFactorLockAfterWrongFactors gives 10 wrong factors and then a good
// one, also on a new pending sign-in.
func TestSecondFactorLockAfterWrongFactors(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t)
	s.set(t, `{"mfa.enabled":true}`)
	s.enroll(t)

	cookie := s.pending(t, "password")

	for i := range authgate.DefaultFactorLimit {
		before := s.denials(t)
		if i == authgate.DefaultFactorLimit-1 {
			// The last attempt also writes the entry of the lock.
			before++
		}

		s.wantRefused(t, "wrong factor", s.factor(t, cookie, recoveryBody("recovery-z"), nil), before)
	}

	for name, held := range map[string]string{"the old cookie": cookie, "a new cookie": s.pending(t, "password")} {
		before := s.denials(t)
		s.wantRefused(
			t,
			"good factor under the lock, "+name,
			s.factor(t, held, recoveryBody("recovery-a"), nil),
			before,
		)
	}
}

// TestServerRefusesRequireForAll proves that a server takes the value from no
// layer: the settings route, a stored row and the static layer.
func TestServerRefusesRequireForAll(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t)
	s.set(t, `{"mfa.enabled":true}`)

	ts := httptest.NewServer(s.handler)
	defer ts.Close()

	_, etag := readSettings(t, ts.URL)

	status, body := patchSettings(t, ts.URL, etag, `{"mfa.requireForAll":true}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "cannot enroll one at the sign-in") {
		t.Errorf("PATCH = %d %s, want 400 with the reason", status, body)
	}

	wantAnswer(t, "password of a person with no factor", s.password(t), http.StatusNoContent, "")

	st, blobs, authn := requireServerPorts(t)

	_, err := dustpan.NewServer(append(fullServerOptions(t, st, blobs, authn), dustpan.WithSettings(
		st.SettingStore(), nil, settingtest.StaticMap{mfa.SettingRequireForAll: settingtest.File("true")},
	))...)
	if !errors.Is(err, dustpan.ErrInvalidOption) || !strings.Contains(err.Error(), mfa.SettingRequireForAll) {
		t.Errorf("NewServer with a static value = %v, want ErrInvalidOption that names the setting", err)
	}
}

// TestStoredRequireForAllIsIgnored stores the value through a server that takes
// it, as a restored backup or another version does, and then starts a server
// that refuses it.
func TestStoredRequireForAllIsIgnored(t *testing.T) {
	t.Parallel()

	old := newMFAServer(t, dustpan.AllowMFALockout())
	old.set(t, `{"mfa.enabled":true,"mfa.requireForAll":true}`)
	old.pending(t, "a server that takes the value")

	_, blobs, authn := requireServerPorts(t)

	srv, err := dustpan.NewServer(append(fullServerOptions(t, old.st, blobs, authn),
		localUserSettings(old.st), dustpan.WithPublicURL(localPublicURL),
		dustpan.WithIdempotencyStore(old.st.Idempotency(testWrapper(t))))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	next := mfaServer{handler: startedHandler(t, srv), st: old.st, person: old.person}
	wantAnswer(t, "password of a person with no factor", next.password(t), http.StatusNoContent, "")
}

// TestRequireForAllWithMFAOffAsksForNoFactor checks that a person with no
// factor can enroll the first one while mfa.enabled is off, also with
// mfa.requireForAll on.
func TestRequireForAllWithMFAOffAsksForNoFactor(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t, dustpan.AllowMFALockout())
	s.set(t, `{"mfa.requireForAll":true}`)

	signIn := s.password(t)
	wantAnswer(t, "password", signIn, http.StatusNoContent, "")

	r := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/dustpan/v1/me/passkeys/register/begin", strings.NewReader("{}"),
	)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", localPublicURL)
	r.Header.Set("X-Dustpan-Csrf", s.readSession(t, sessionOf(t, signIn)).csrf)

	for _, c := range signIn.Result().Cookies() {
		r.Header.Add("Cookie", c.Name+"="+c.Value)
	}

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, r)
	wantAnswer(t, "start the enrollment of the first factor", rec, http.StatusOK, "")
}

// TestKeyedSecondFactor exercises a real one-use recovery code, session
// write and replay record over the same SQLite store.
func TestKeyedSecondFactor(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t)
	s.set(t, `{"mfa.enabled":true}`)
	s.enroll(t)
	cookie := s.pending(t, "password")
	body := recoveryBody("recovery-a")
	keyed := func(r *http.Request) { r.Header.Set("Idempotency-Key", "factor-one") }

	bad := s.factor(t, cookie, body, func(r *http.Request) { r.Header.Set("Idempotency-Key", "") })
	wantAnswer(t, "empty key", bad, http.StatusBadRequest, "request.idempotency-key-invalid")

	before := s.denials(t)
	s.wantRefused(t, "bad code", s.factor(t, cookie, recoveryBody("recovery-z"), keyed), before)

	// A 401 releases the key. A successful answer consumes the code only once.
	first := s.factor(t, cookie, body, keyed)
	s.wantSession(t, "good code", first)
	stored := s.sessionForFactor(t, first)
	again := s.factor(t, cookie, body, keyed)
	headertest.CheckRecord(t, "signInWithSecondFactor",
		headertest.Answer{Status: first.Code, Header: first.Header(), Body: first.Body.String()},
		headertest.Answer{Status: again.Code, Header: again.Header(), Body: again.Body.String()})
	if len(again.Header().Values("Set-Cookie")) != 0 || !strings.Contains(again.Body.String(), stored.ID) ||
		strings.Contains(again.Body.String(), sessionOf(t, first)) || strings.Contains(again.Body.String(), cookie) {
		t.Fatal("the replay must identify the session without returning credentials")
	}

	changed := s.factor(t, cookie, recoveryBody("recovery-b"), keyed)
	wantAnswer(t, "another factor", changed, http.StatusUnprocessableEntity, "request.idempotency-key-reused")

	other := s.factor(t, s.pending(t, "another password"), body, keyed)
	wantAnswer(t, "another sign-in", other, http.StatusUnprocessableEntity, "request.idempotency-key-reused")

	left, err := s.st.RecoveryCodesLeft(t.Context(), s.person)
	if err != nil || left != mfa.RecoveryCodeCount-1 {
		t.Fatalf("recovery codes left = %d, %v", left, err)
	}

	// Recheck the generation even for the exact request that just succeeded.
	_, err = s.st.BumpGeneration(
		t.Context(),
		s.person,
		session.BumpPassword,
		stored.Generation,
		s.entry(audit.OutcomeSuccess),
	)
	if err != nil {
		t.Fatalf("bump generation: %v", err)
	}

	before = s.denials(t)
	s.wantRefused(t, "replay after generation change", s.factor(t, cookie, body, keyed), before)
}

func (s mfaServer) sessionForFactor(t *testing.T, rec *httptest.ResponseRecorder) session.Session {
	t.Helper()

	value, err := session.ParseSecret(sessionOf(t, rec))
	if err != nil {
		t.Fatalf("read session secret: %v", err)
	}

	match, err := s.st.GetSessionByDigest(t.Context(), session.DigestOf(value))
	if err != nil {
		t.Fatalf("read session: %v", err)
	}

	return match.Session
}
