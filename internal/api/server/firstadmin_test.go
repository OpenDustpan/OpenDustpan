package server_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/firstadminsvc"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/firstadmin"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// The fixed values of the first administrator tests.
const (
	faOfferPath  = "/api/server/first-administrator"
	faRedeemPath = "/api/server/first-administrator/redeem"
	faReason     = "first administrator of the new installation"
	faAlice      = "prn-alice"
	faBob        = "prn-bob"
)

// faAuthenticator signs in the fixed tokens of the tests.
type faAuthenticator struct{}

func (faAuthenticator) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: token, DisplayName: token,
		Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}

	switch token {
	case "boot":
		return staticAdmin(ctx, token)
	case "embedder-admin":
		// An administrator of another authenticator: no token ID, no kind, no
		// credential, as the static bootstrap administrator.
		p.Admin = true
	case "personal-admin":
		p.Admin = true
		p.TokenID = "tok-personal-admin"
		p.Kind = identity.KindPerson
	case "temp-admin":
		p.Admin = true
		p.TemporaryAdministrator = true
		p.TemporaryExpiresAt = faNow().Add(time.Hour)
	case "alice", "bob":
		p.TokenID = "tok-" + token
		p.Kind = identity.KindPerson
	default:
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return p, nil
}

// staticAdmin returns the bootstrap administrator with the subject subject. It
// comes from the real static token.
func staticAdmin(ctx context.Context, subject string) (identity.Principal, error) {
	token := strings.Repeat("b", 32)

	authn, err := identity.NewStaticToken(subject, token)
	if err != nil {
		return identity.Principal{}, fmt.Errorf("static token: %w", err)
	}

	p, err := authn.AuthenticateToken(ctx, token)
	if err != nil {
		return identity.Principal{}, fmt.Errorf("authenticate: %w", err)
	}

	return p, nil
}

// faSpy counts the calls that reach the service, so a test tells the refusal
// of the handler from the refusal of a lower layer.
type faSpy struct {
	inner   apiserver.FirstAdministratorService
	fail    error
	mu      sync.Mutex
	offers  int
	redeems int
}

func (s *faSpy) State(ctx context.Context) (firstadmin.State, error) { return s.inner.State(ctx) }

func (s *faSpy) Offer(ctx context.Context, in firstadminsvc.OfferInput) (firstadminsvc.OfferResult, error) {
	s.mu.Lock()
	s.offers++
	fail := s.fail
	s.mu.Unlock()

	if fail != nil {
		return firstadminsvc.OfferResult{}, fail
	}

	return s.inner.Offer(ctx, in)
}

func (s *faSpy) Redeem(ctx context.Context, in firstadminsvc.RedeemInput) (firstadmin.Result, error) {
	s.mu.Lock()
	s.redeems++
	fail := s.fail
	s.mu.Unlock()

	if fail != nil {
		return firstadmin.Result{}, fail
	}

	return s.inner.Redeem(ctx, in)
}

func (s *faSpy) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.offers + s.redeems
}

// faLog is a log sink that tests read.
type faLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *faLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the log buffer: %w", err)
	}

	return n, nil
}

func (l *faLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

// faClock is the one clock of the fixtures of this file. The server under
// test reads the same clock, so the sign-in ages and the policy times that a
// test sets are relative to the time that the server sees.
//
// The clock is frozen: the time of a sign-in that a row makes with age 0 is
// equal to the time of the server, so that only the window decides the row
// "redeem with a window of 0".
func faClock() func() time.Time {
	return func() time.Time { return time.Date(2026, time.November, 19, 12, 0, 0, 0, time.UTC) }
}

// faNow returns the time of faClock.
func faNow() time.Time { return faClock()() }

// faFixture is a handler over a real SQLite store with the first
// administrator service, two persons (alice and bob) and no grant.
type faFixture struct {
	store    *sqlite.Store
	path     string
	sessions *session.Sessions
	handler  testHandler
	limiter  *fakeLimiter
	spy      *faSpy
	log      *faLog
}

func newFAFixture(t *testing.T) faFixture {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	st := openServerTemplateStore(t, path)
	logs := &faLog{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	logger := slog.New(
		slog.NewTextHandler(logs, &slog.HandlerOptions{AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil}),
	)

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	authz, err := access.NewAuthorizer(
		access.AuthorizerConfig{
			Now:         nil,
			Store:       st,
			Callers:     st,
			Collections: stubCollections{},
			Units:       st,
			Principals:  st,
		},
	)
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	reach := access.ReachConfig{
		Settings: access.FixedSettings(true),
		Grants:   st, Roles: st, Callers: st, Principals: st, Collections: stubCollections{}, Units: st,
		Now: nil,
	}

	grants, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz, Reach: reach, Now: nil, NewID: nil,
		BootstrapAdmins: []string{"boot"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	principals, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      st,
		Guard:      grants,
		GroupReach: grants,
		Namespaces: st,
		Tokens:     grants,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	tokens, err := accesstoken.NewService(accesstoken.Config{
		TempAdmins: nil,
		Store:      st,
		Audit:      st,
		Principals: st,
		Guard:      noFreshStepGuard(t),
		Authorizer: authz,
		Reach:      reach,
		Logger:     nil,
		Now:        nil,
		NewID:      nil,
		Makers:     nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	policies, err := session.NewPolicies(session.PolicyConfig{Store: st, Now: faClock()})
	if err != nil {
		t.Fatalf("session policy service: %v", err)
	}

	sessions, err := session.NewSessions(
		session.SessionsConfig{Store: st, Providers: st, Inactivity: nil, Now: faClock()},
	)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	svc, err := firstadminsvc.New(firstadminsvc.Config{
		Store: st, Principals: principals, TempAdmins: st, Audit: audit.ServerStore(st), Now: faClock(),
		Random: rand.Reader, GrantID: func() string { return ident.NewID(access.GrantIDPrefix) },
		Window: func(ctx context.Context) time.Duration {
			p, policyErr := policies.Policy(ctx)
			if policyErr != nil {
				return 0
			}

			return p.FreshAuth
		},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("first administrator service: %v", err)
	}

	spy := &faSpy{inner: svc, fail: nil, mu: sync.Mutex{}, offers: 0, redeems: 0}
	limiter := &fakeLimiter{gate: nil, mu: sync.Mutex{}, failures: 0, refuse: false, slow: false}

	handler, err := newCheckedHandler(t, &apiserver.Config{
		AddressGate:      nil,
		Agent:            nil,
		ProxyRules:       nil,
		Cursors:          testCursors(t),
		LocalUsers:       nil,
		Preferences:      nil,
		GitHostLinks:     nil,
		Settings:         nil,
		GitHost:          nil,
		Idempotency:      nil,
		Workers:          nil,
		InstallationKind: "",
		StateWriteGates:  stategate.Effective{Mode: "", Reason: "", Checked: nil, Unchecked: nil},
		Now:              faClock(),
		TempAdmins:       nil,
		Authenticator:    faAuthenticator{},
		Authorizer:       authz,
		Logger:           logger,
		Namespaces:       namespaces,
		Backups:          nil,
		Restores:         nil,
		Maintenance:      newFakeMaintenance(maintenance.StateNormal),
		Metrics:          stubMetrics{},
		Version:          "",
		Schema:           stubSchema{migrations: nil},
		Journal:          nil,
		Principals:       principals,
		Tokens:           tokens,
		Access:           grants,
		Audit:            st,
		OnAuditFailure:   nil,
		DeletedUnits:     nil,
		AuditChain:       nil,
		AuditSinks:       nil,
		Gates:            nil,
		UnitLocks:        nil,
		SessionPolicy:    policies,
		SessionKeys:      nil,
		SignIn: &apiserver.SignIn{
			Rebind:              nil,
			CASAllowedRanges:    nil,
			HeaderAllowedRanges: nil,
			Service: newTestSignInService(
				t,
				st,
				sessions,
				principals,
			),
			OnDevRefused:        nil,
			Sealer:              testSealer(),
			StateSealer:         testStateSealer(),
			OnExchangeLimit:     nil,
			ChallengeSealer:     nil,
			Switch:              nil,
			DevCode:             nil,
			DevAdmin:            noBootstrapAdmin,
			Sessions:            sessions,
			Limiter:             limiter,
			Stored:              nil,
			Admin:               nil,
			PasswordProviders:   nil,
			Origins:             []string{signInBase},
			Providers:           corpProviders(),
			PasswordLimiter:     nil,
			Passkeys:            nil,
			PasskeySignIn:       nil,
			PasskeyBeginLimiter: nil, SecondFactorBeginLimiter: nil,
			PasskeyLimiter: nil,
			SecondFactor:   nil, MFA: nil, Directories: nil, EnrollmentCodes: nil, TOTPEnrollment: nil,
		}, ConsoleSignIn: consolesignin.Stored,
		CheckpointEpochs:   nil,
		DenialLimiter:      nil,
		Instances:          nil,
		Agreement:          nil,
		StoreChecks:        nil,
		Reach:              reach,
		FirstAdministrator: spy,
		LockRecorder:       nil,
		NamespaceRecorder:  nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	handler.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return false }))

	f := faFixture{
		store: st, path: path, sessions: sessions, handler: handler, limiter: limiter, spy: spy, log: logs,
	}

	for _, subject := range []string{"alice", "bob"} {
		f.person(t, subject)
	}

	return f
}

// person stores the live person "prn-<subject>".
func (f faFixture) person(t *testing.T, subject string) {
	t.Helper()

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-" + subject, Subject: subject,
		DisplayName: subject, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	if err := f.store.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(p.ID))); err != nil {
		t.Fatalf("seed person %s: %v", subject, err)
	}
}

// faCaller is how a request signs in: a token, or a console session.
type faCaller struct {
	headers map[string]string
	token   string
	session string
	age     time.Duration
	noCSRF  bool
}

func asToken(token string) faCaller {
	return faCaller{headers: nil, token: token, session: "", age: 0, noCSRF: false}
}

// asSession is the console session of the person with the subject, with a
// sign-in now.
func asSession(subject string) faCaller {
	return faCaller{headers: nil, token: "", session: subject, age: 0, noCSRF: false}
}

// signedInAgo returns the caller with a sign-in that is age old.
func (c faCaller) signedInAgo(age time.Duration) faCaller {
	c.age = -age

	return c
}

// withoutCSRF returns the caller with no CSRF value.
func (c faCaller) withoutCSRF() faCaller {
	c.noCSRF = true

	return c
}

// with returns the caller with the extra request headers.
func (c faCaller) with(headers map[string]string) faCaller {
	c.headers = headers

	return c
}

// sessionOf starts a console session of the person "prn-<subject>" with a
// sign-in at authTime, and returns its cookie and CSRF value.
func (f faFixture) sessionOf(t *testing.T, subject string, authTime time.Time) (*http.Cookie, string) {
	t.Helper()

	base := accessFixture{
		store: f.store, path: f.path, sessions: f.sessions, handler: f.handler, passwords: f.limiter, tokens: nil,
	}

	return base.sessionOf(t, subject, authTime)
}

// send sends one request as who.
func (f faFixture) send(t *testing.T, method, target, body string, who faCaller) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	switch {
	case who.token != "":
		req.Header.Set("Authorization", "Bearer "+who.token)
	case who.session != "":
		cookie, csrf := f.sessionOf(t, who.session, faNow().Add(who.age))

		req.AddCookie(cookie)
		req.Header.Set("Sec-Fetch-Site", "same-origin")

		if !who.noCSRF {
			req.Header.Set(apiserver.CSRFHeader, csrf)
		}
	default:
		// No credential: the request is sent as it is.
	}

	for k, v := range who.headers {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	return rec
}

// offerDoc is the answer of the offer on the wire.
type offerDoc struct {
	Principal string `json:"principal"`
	Code      string `json:"code"`
	ExpiresAt string `json:"expiresAt"`
}

type faErrorBody struct {
	ErrorCode      string `json:"errorCode"`
	Message        string `json:"message"`
	Reauthenticate string `json:"reauthenticate"`
}

// want fails unless rec has status and, when code is not empty, the error code.
func faWant(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if rec.Code != status {
		t.Fatalf("%s: status = %d, want %d (%s)", what, rec.Code, status, rec.Body.String())
	}

	if code == "" {
		return
	}

	var body faErrorBody
	decodeInto(t, rec.Body.String(), &body)

	if body.ErrorCode != code {
		t.Fatalf("%s: errorCode = %q, want %q (%s)", what, body.ErrorCode, code, rec.Body.String())
	}
}

// offer asks for a code for person as the bootstrap administrator and returns the code.
func (f faFixture) offer(t *testing.T) string {
	t.Helper()

	rec := f.send(t, http.MethodPost, faOfferPath, faOfferBody(faAlice), asToken("boot"))
	faWant(t, "offer", rec, http.StatusCreated, "")

	var got offerDoc

	decodeInto(t, rec.Body.String(), &got)

	if got.Principal != faAlice || len(got.Code) != firstadmin.CodeLength || got.ExpiresAt == "" {
		t.Fatalf("offer answer = %s", rec.Body.String())
	}

	return got.Code
}

func faOfferBody(person string) string {
	return fmt.Sprintf(`{"principal":%q,"reason":%q}`, person, faReason)
}

func faCodeBody(code string) string { return fmt.Sprintf(`{"code":%q}`, code) }

// state reads the marker and the open offer.
// faState is the answer of the read: the marker is set, an offer is open.
type faState struct {
	made    bool
	offered bool
}

func (f faFixture) state(t *testing.T) faState {
	t.Helper()

	rec := f.send(t, http.MethodGet, faOfferPath, "", asToken("boot"))
	faWant(t, "read state", rec, http.StatusOK, "")

	var got struct {
		Offer json.RawMessage `json:"offer"`
		Made  bool            `json:"made"`
	}

	decodeInto(t, rec.Body.String(), &got)

	return faState{made: got.Made, offered: string(got.Offer) != "null"}
}

// setWindow stores the fresh-authentication window of the session policy.
func (f faFixture) setWindow(t *testing.T, window time.Duration) {
	t.Helper()

	_, err := f.store.UpdateSessionPolicy(t.Context(), func(old session.Policy) (session.Policy, audit.Entry, error) {
		old.FreshAuth, old.FreshAuthDefault, old.UpdatedAt = window, false, faNow()

		return old, policyChangeEntry(faNow()), nil
	})
	if err != nil {
		t.Fatalf("set the window to %s: %v", window, err)
	}
}

// serverEntries returns the audit entries of the scope @server with action.
func (f faFixture) serverEntries(t *testing.T, action string) []audit.Entry {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	var out []audit.Entry

	for i := range listing.Entries {
		if action == "" || listing.Entries[i].Action == action {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

// wantNoGrantOf fails when the person holds a grant: nothing was made.
func (f faFixture) wantOpen(t *testing.T, what string) {
	t.Helper()

	if f.state(t).made {
		t.Fatalf("%s: the marker is stored, want none", what)
	}
}

// faReq is one request of a test: the method, the target, the body and the
// caller. The text "%CODE%" in the target, the body or a header value is the
// code of the offer that the test made first.
type faReq struct {
	method string
	target string
	body   string
	who    faCaller
}

// faWanted is the answer that a row expects: the status, the error code, the
// rule that the failure entry names, the number of calls that reach the
// service and the units of the failure budget that the request spends.
type faWanted struct {
	status       int
	code         string
	rule         string
	serviceCalls int
	failures     int
}

// faRow is one hostile row of the handler layer.
type faRow struct {
	name string
	req  faReq
	want faWanted
	// offered makes an offer for alice before the request.
	offered bool
	// windowZero sets the freshness window of the session policy to 0.
	windowZero bool
	// budgetSpent makes the failure limiter of the address refuse.
	budgetSpent bool
}

const (
	faNoCode  = ""
	faNoRule  = ""
	faNoCalls = 0
	faNoCost  = 0
)

// faWrongCode is a code of the right form that no offer made: 43 characters
// "A". TestFirstAdministratorWrongCodeForm checks the form.
const faWrongCode = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func faOfferReq(body string, who faCaller) faReq {
	return faReq{method: http.MethodPost, target: faOfferPath, body: body, who: who}
}

func faRedeemReq(body string, who faCaller) faReq {
	return faReq{method: http.MethodPost, target: faRedeemPath, body: body, who: who}
}

// faOfferRows are the hostile rows of the offer.
func faOfferRows() []faRow {
	body := faOfferBody(faAlice)
	boot := asToken("boot")

	return []faRow{
		{
			name: "offer with an unknown field", offered: false, windowZero: false, budgetSpent: false,
			req:  faOfferReq(`{"principal":"prn-alice","reason":"r","admin":true}`, boot),
			want: faWanted{http.StatusBadRequest, "request.body-invalid", "body-invalid", faNoCalls, faNoCost},
		},
		{
			name: "offer with a body over the limit", offered: false, windowZero: false, budgetSpent: false,
			req: faOfferReq(`{"principal":"prn-alice","reason":"`+strings.Repeat("a", 5000)+`"}`, boot),
			want: faWanted{
				http.StatusRequestEntityTooLarge, "request.body-too-large", "body-too-large", faNoCalls, faNoCost,
			},
		},
		{
			name: "offer with a query value", offered: false, windowZero: false, budgetSpent: false,
			req: faReq{
				method: http.MethodPost, target: faOfferPath + "?principal=prn-alice", body: body, who: boot,
			},
			want: faWanted{http.StatusBadRequest, "request.invalid-query", "query-not-empty", faNoCalls, faNoCost},
		},
		{
			name: "offer with an Idempotency-Key", offered: false, windowZero: false, budgetSpent: false,
			req: faOfferReq(body, boot.with(map[string]string{"Idempotency-Key": "k1"})),
			want: faWanted{
				http.StatusBadRequest, "request.idempotency-key-unsupported", "idempotency-key", faNoCalls, faNoCost,
			},
		},
		{
			name: "offer with a non-admin token", offered: false, windowZero: false, budgetSpent: false,
			req:  faOfferReq(body, asToken("bob")),
			want: faWanted{http.StatusForbidden, "access.denied", faNoRule, faNoCalls, faNoCost},
		},
		{
			name: "offer with a personal token with Admin", offered: false, windowZero: false, budgetSpent: false,
			req:  faOfferReq(body, asToken("personal-admin")),
			want: faWanted{http.StatusForbidden, "access.denied", "caller-not-bootstrap", faNoCalls, faNoCost},
		},
		{
			name:    "offer with an administrator of another authenticator",
			offered: false, windowZero: false, budgetSpent: false,
			req:  faOfferReq(body, asToken("embedder-admin")),
			want: faWanted{http.StatusForbidden, "access.denied", "caller-not-bootstrap", faNoCalls, faNoCost},
		},
		{
			name: "offer with a temporary administrator", offered: false, windowZero: false, budgetSpent: false,
			req:  faOfferReq(body, asToken("temp-admin")),
			want: faWanted{http.StatusForbidden, "access.denied", "caller-not-bootstrap", faNoCalls, faNoCost},
		},
		{
			name: "offer with a console session", offered: false, windowZero: false, budgetSpent: false,
			req:  faOfferReq(body, asSession("alice")),
			want: faWanted{http.StatusForbidden, "access.denied", faNoRule, faNoCalls, faNoCost},
		},
	}
}

// faRedeemRows are the hostile rows of the redeem.
func faRedeemRows() []faRow {
	code := `{"code":"%CODE%"}`
	alice := asSession("alice")
	freshStep := "mfa.fresh-step-required"
	invalid := "first-administrator.code-invalid"

	return []faRow{
		{
			name: "redeem with an access token", offered: true, windowZero: false, budgetSpent: false,
			req:  faRedeemReq(code, asToken("alice")),
			want: faWanted{http.StatusForbidden, freshStep, "no-console-session", faNoCalls, faNoCost},
		},
		{
			name: "redeem with no CSRF value", offered: true, windowZero: false, budgetSpent: false,
			req:  faRedeemReq(code, alice.withoutCSRF()),
			want: faWanted{http.StatusForbidden, faNoCode, faNoRule, faNoCalls, faNoCost},
		},
		{
			name: "redeem with a stale sign-in", offered: true, windowZero: false, budgetSpent: false,
			req:  faRedeemReq(code, alice.signedInAgo(24*time.Hour)),
			want: faWanted{http.StatusForbidden, freshStep, "stale-sign-in", faNoCalls, faNoCost},
		},
		{
			name: "redeem with a window of 0", offered: true, windowZero: true, budgetSpent: false,
			req:  faRedeemReq(code, alice),
			want: faWanted{http.StatusForbidden, freshStep, "stale-sign-in", faNoCalls, faNoCost},
		},
		{
			name: "redeem with an unknown field", offered: true, windowZero: false, budgetSpent: false,
			req:  faRedeemReq(`{"code":"%CODE%","principal":"prn-bob"}`, alice),
			want: faWanted{http.StatusBadRequest, "request.body-invalid", "body-invalid", faNoCalls, faNoCost},
		},
		{
			name:        "redeem with a body over the limit",
			offered:     true,
			windowZero:  false,
			budgetSpent: false,
			req:         faRedeemReq(`{"code":"`+strings.Repeat("a", 5000)+`"}`, alice),
			want: faWanted{
				http.StatusRequestEntityTooLarge,
				"request.body-too-large",
				"body-too-large",
				faNoCalls,
				faNoCost,
			},
		},
		{
			name: "redeem with the code in the query", offered: true, windowZero: false, budgetSpent: false,
			req:  faReq{method: http.MethodPost, target: faRedeemPath + "?code=%CODE%", body: code, who: alice},
			want: faWanted{http.StatusBadRequest, "request.invalid-query", "query-not-empty", faNoCalls, faNoCost},
		},
		{
			name: "redeem with an Idempotency-Key", offered: true, windowZero: false, budgetSpent: false,
			req: faRedeemReq(code, alice.with(map[string]string{"Idempotency-Key": "k1"})),
			want: faWanted{
				http.StatusBadRequest, "request.idempotency-key-unsupported", "idempotency-key", faNoCalls, faNoCost,
			},
		},
		{
			name: "redeem with the code only in a header", offered: true, windowZero: false, budgetSpent: false,
			req: faRedeemReq(faCodeBody(faWrongCode), alice.with(map[string]string{
				"X-Dustpan-Code": "%CODE%", "Authorization-Code": "%CODE%",
			})),
			want: faWanted{http.StatusBadRequest, invalid, "code-invalid", 1, 1},
		},
		{
			name: "redeem with a wrong code spends the failure budget", offered: true, windowZero: false,
			budgetSpent: false,
			req:         faRedeemReq(faCodeBody(faWrongCode), alice),
			want:        faWanted{http.StatusBadRequest, invalid, "code-invalid", 1, 1},
		},
		{
			name: "redeem with a code of another form spends the failure budget", offered: true, windowZero: false,
			budgetSpent: false,
			req:         faRedeemReq(faCodeBody("short"), alice),
			want:        faWanted{http.StatusBadRequest, invalid, "code-form", 1, 1},
		},
		{
			name: "redeem of the code of another person", offered: true, windowZero: false, budgetSpent: false,
			req:  faRedeemReq(code, asSession("bob")),
			want: faWanted{http.StatusBadRequest, invalid, "code-invalid", 1, 1},
		},
		{
			name: "redeem with the failure budget spent", offered: true, windowZero: false, budgetSpent: true,
			req:  faRedeemReq(code, alice),
			want: faWanted{http.StatusTooManyRequests, faNoCode, faNoRule, faNoCalls, faNoCost},
		},
	}
}

// faSubstitute replaces the text "%CODE%" in the request with code.
func faSubstitute(req faReq, code string) faReq {
	req.target = strings.ReplaceAll(req.target, "%CODE%", code)
	req.body = strings.ReplaceAll(req.body, "%CODE%", code)

	headers := make(map[string]string, len(req.who.headers))
	for k, v := range req.who.headers {
		headers[k] = strings.ReplaceAll(v, "%CODE%", code)
	}

	req.who.headers = headers

	return req
}

// TestHandlerHostileRows sends hostile input to the handler layer. Each row
// that the handler refuses itself shows that no call reached the service, so
// the row fails when the guard of the handler is removed, even though the
// service and the store hold the same rule.
func TestHandlerHostileRows(t *testing.T) {
	t.Parallel()

	for _, tc := range append(faOfferRows(), faRedeemRows()...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runFAHostileRow(t, &tc)
		})
	}

	for _, tc := range faSeamRows() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runFASeamRow(t, &tc)
		})
	}
}

// faCause is text that only a cause of the service holds. No answer of the
// route may hold it.
const faCause = "cause-text-of-the-store-9f3a"

// faSeamRow is a hostile row of the redeem that the real session checker
// cannot send: the row sets the owner of the console session, or the error of
// the service, with a test seam. Each row shows a guard of the handler.
type faSeamRow struct {
	name string
	// ownerKind and ownerID are the owner of the console session.
	ownerKind principal.Kind
	ownerID   string
	// serviceErr is the error that the service returns. A nil error means that
	// the row must not reach the service.
	serviceErr error
	rule       string
	calls      int
}

func faSeamRows() []faSeamRow {
	return []faSeamRow{
		{
			name:       "redeem with a session of a service principal",
			ownerKind:  principal.KindService,
			ownerID:    "prn-alice",
			serviceErr: nil,
			rule:       faRuleNoSessionWire,
			calls:      faNoCalls,
		},
		{
			name: "redeem with a session that has no owner ID", ownerKind: principal.KindPerson, ownerID: "",
			serviceErr: nil, rule: faRuleNoSessionWire, calls: faNoCalls,
		},
		{
			name: "redeem with a session that the store refuses", ownerKind: principal.KindPerson, ownerID: faAlice,
			serviceErr: fmt.Errorf("store %s: %w", faCause, firstadmin.ErrSessionInvalid), rule: faNoRule, calls: 1,
		},
		{
			name: "redeem with a sign-in that the store refuses", ownerKind: principal.KindPerson, ownerID: faAlice,
			serviceErr: fmt.Errorf("store %s: %w", faCause, firstadmin.ErrStaleSignIn), rule: faNoRule, calls: 1,
		},
	}
}

// TestRefusedSessionOfTheStoreNamesTheSignIn makes the store refuse the session
// that the handler accepted. The answer names the sign-in of that session.
func TestRefusedSessionOfTheStoreNamesTheSignIn(t *testing.T) {
	t.Parallel()

	for _, cause := range []error{firstadmin.ErrSessionInvalid, firstadmin.ErrStaleSignIn} {
		f := newFAFixture(t)
		f.spy.fail = cause

		rec := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(faWrongCode), asSession("alice"))
		faWant(t, cause.Error(), rec, http.StatusForbidden, "mfa.fresh-step-required")

		var body faErrorBody
		decodeInto(t, rec.Body.String(), &body)

		if body.Reauthenticate != "/api/server/sign-in/corp?fresh=1" {
			t.Errorf("%v: reauthenticate = %q, want the sign-in of the session", cause, body.Reauthenticate)
		}
	}
}

// TestUnavailableServiceGivesA500WithNoDetail makes the service fail with an
// error that no row of the mapping names, and with ErrUnavailable. The answer
// is a 500 that holds nothing of the cause and no coded text. A mutant that
// maps the default case to a 4xx or to the text of the cause fails this test.
func TestUnavailableServiceGivesA500WithNoDetail(t *testing.T) {
	t.Parallel()

	failures := []struct {
		name string
		err  error
	}{
		{name: "service unavailable", err: fmt.Errorf("%w: %s", firstadminsvc.ErrUnavailable, faCause)},
		{name: "error that no row names", err: errFACause},
	}

	for _, tc := range failures {
		for _, route := range []string{faOfferPath, faRedeemPath} {
			t.Run(tc.name+" "+route, func(t *testing.T) {
				t.Parallel()

				checkFAServiceFailure(t, tc.name, tc.err, route)
			})
		}
	}
}

// errFACause is an error that no row of the mapping names.
var errFACause = errors.New(faCause)

// checkFAServiceFailure makes the service fail with err on route and checks
// that the answer is a 500 that holds nothing of the cause.
func checkFAServiceFailure(t *testing.T, name string, err error, route string) {
	t.Helper()

	f := newFAFixture(t)
	code := f.offer(t)

	f.spy.fail = err

	body, who := faOfferBody(faAlice), asToken("boot")
	if route == faRedeemPath {
		body, who = faCodeBody(code), asSession("alice")
	}

	rec := f.send(t, http.MethodPost, route, body, who)
	faWant(t, name, rec, http.StatusInternalServerError, "")

	for _, leak := range []string{faCause, "unavailable", "first-administrator.", code} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("the answer holds %q: %s", leak, rec.Body.String())
		}
	}
}

// faRuleNoSessionWire is the rule of the failure entry of a request with no
// console session of a person.
const faRuleNoSessionWire = "no-console-session"

// runFASeamRow sends the redeem of one seam row. The answer is the 403 of a
// missing fresh step, the failure budget stays as it was, the answer holds
// nothing of the cause, and a row with no error of the service never reaches
// the service.
func runFASeamRow(t *testing.T, tc *faSeamRow) {
	t.Helper()

	f := newFAFixture(t)
	f.spy.fail = tc.serviceErr

	callsBefore := f.spy.calls()
	budgetBefore := f.limiter.count()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, faRedeemPath,
		strings.NewReader(faCodeBody(faWrongCode)))
	req.Header.Set("Content-Type", "application/json")

	// The principal of a console session: no administrator, no token ID.
	caller := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: "alice", DisplayName: "alice",
		Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}

	owner := session.Owner{
		ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: tc.ownerID, Subject: "", DisplayName: "",
		Kind: tc.ownerKind, BreakGlass: false,
	}
	rec := httptest.NewRecorder()
	apiserver.ServeRedeemFirstAdministratorForTest(f.handler.Handler, rec, req, caller, owner)

	faWant(t, tc.name, rec, http.StatusForbidden, "mfa.fresh-step-required")

	if got := f.spy.calls() - callsBefore; got != tc.calls {
		t.Fatalf("%s: service calls = %d, want %d", tc.name, got, tc.calls)
	}

	if got := f.limiter.count() - budgetBefore; got != 0 {
		t.Fatalf("%s: failure budget spent = %d, want 0", tc.name, got)
	}

	for _, leak := range []string{faCause, "first-administrator.", firstadmin.ErrSessionInvalid.Error()} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("%s: the answer holds %q: %s", tc.name, leak, rec.Body.String())
		}
	}

	if tc.rule != "" {
		f.wantFailureRule(t, tc.name, faRedeemPath, tc.rule)
	}
}

// runFAHostileRow sends the request of one row to a new fixture and checks the
// answer, the calls that reached the service, the failure budget and the audit
// entry of the refusal.
func runFAHostileRow(t *testing.T, tc *faRow) {
	t.Helper()

	f := newFAFixture(t)

	code := ""
	if tc.offered {
		code = f.offer(t)
	}

	if tc.windowZero {
		f.setWindow(t, 0)
	}

	if tc.budgetSpent {
		f.limiter.refuseFromNow()
	}

	req := faSubstitute(tc.req, code)
	callsBefore := f.spy.calls()
	budgetBefore := f.limiter.count()

	rec := f.send(t, req.method, req.target, req.body, req.who)
	faWant(t, tc.name, rec, tc.want.status, tc.want.code)

	if got := f.spy.calls() - callsBefore; got != tc.want.serviceCalls {
		t.Fatalf("service calls = %d, want %d: the handler must refuse before the service", got, tc.want.serviceCalls)
	}

	if got := f.limiter.count() - budgetBefore; got != tc.want.failures {
		t.Fatalf("failure budget spent = %d, want %d", got, tc.want.failures)
	}

	f.wantOpen(t, tc.name)

	if tc.want.rule != "" {
		f.wantFailureRule(t, tc.name, req.target, tc.want.rule)
	}

	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
}

// TestHandlerRedeemMakesTheFirstAdministrator is the answer of the route in
// the good case: the answer, the grant, the marker and the closed route.
func TestHandlerRedeemMakesTheFirstAdministrator(t *testing.T) {
	t.Parallel()

	f := newFAFixture(t)
	code := f.offer(t)

	rec := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice"))
	faWant(t, "redeem", rec, http.StatusOK, "")

	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("redeem Cache-Control = %q, want no-store", got)
	}

	var got struct {
		Principal string `json:"principal"`
		Role      string `json:"role"`
		Grant     string `json:"grant"`
		MadeAt    string `json:"madeAt"`
	}

	decodeInto(t, rec.Body.String(), &got)

	if got.Principal != faAlice || got.Role != access.RoleSiteAdministrator || got.Grant == "" || got.MadeAt == "" {
		t.Fatalf("redeem answer = %s", rec.Body.String())
	}

	if got := f.state(t); !got.made || got.offered {
		t.Fatalf("state made = %v, offer = %v, want made and no offer", got.made, got.offered)
	}

	// The route is closed for each caller.
	again := f.send(t, http.MethodPost, faOfferPath, faOfferBody(faBob), asToken("boot"))
	faWant(t, "offer after the marker", again, http.StatusConflict, "first-administrator.already-made")

	f.wantEntries(t)
}

// wantEntries fails unless the audit log holds the offer entry and one
// successful redeem entry with the reason of the offer.
func (f faFixture) wantEntries(t *testing.T) {
	t.Helper()

	offers := f.serverEntries(t, string(identity.ActionServerOfferFirstAdministrator))
	redeems := f.serverEntries(t, string(identity.ActionCallerRedeemFirstAdministrator))

	succeeded := 0

	for i := range redeems {
		if redeems[i].Outcome != audit.OutcomeSuccess {
			continue
		}

		succeeded++

		if redeems[i].Reason != faReason || redeems[i].Subject != "alice" {
			t.Fatalf("redeem entry reason = %q subject = %q", redeems[i].Reason, redeems[i].Subject)
		}
	}

	if len(offers) == 0 || succeeded != 1 {
		t.Fatalf("offer entries = %d, successful redeem entries = %d, want some and 1", len(offers), succeeded)
	}
}

// TestRedeemIgnoresFreshAuthEnabled: the redeem reads only the window of the
// session policy. A stale sign-in is refused and a fresh sign-in is accepted
// whatever the installation settings say, and the source of the route names no
// setting.
func TestRedeemIgnoresFreshAuthEnabled(t *testing.T) {
	t.Parallel()

	f := newFAFixture(t)
	code := f.offer(t)

	stale := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice").signedInAgo(24*time.Hour))
	faWant(t, "stale sign-in", stale, http.StatusForbidden, "mfa.fresh-step-required")

	fresh := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice"))
	faWant(t, "fresh sign-in", fresh, http.StatusOK, "")

	source, err := packageSources.ReadFile("firstadmin.go")
	if err != nil {
		t.Fatalf("read the source of the route: %v", err)
	}

	for _, banned := range []string{"freshAuthEnabled", "h.settings", "FreshAuthEnabled"} {
		if bytes.Contains(source, []byte(banned)) {
			t.Fatalf("firstadmin.go names %q: the redeem must not ask the setting", banned)
		}
	}
}

// TestRedeemNeedsAFactorThatCounts: while built-in MFA is on, a recent sign-in
// that gave no second factor cannot redeem the code, and a policy that cannot be
// read refuses too. The code stays open, so the same session redeems it after
// the setting goes off.
func TestRedeemNeedsAFactorThatCounts(t *testing.T) {
	t.Parallel()

	f := newFAFixture(t)
	code := f.offer(t)

	apiserver.SetMFAForTest(f.handler.Handler, stepPolicy{on: true, err: nil})

	// With no access cookie, the session has no record of a factor.
	bare := f
	bare.handler.jar = nil

	noFactor := bare.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice"))
	faWant(t, "a sign-in with no second factor", noFactor, http.StatusForbidden, "mfa.fresh-step-required")

	// A session of a provider that is gone can give no step of any kind.
	apiserver.SetSecondFactorForTest(f.handler.Handler, new(fakeSecondFactor))

	base := accessFixture{
		store: f.store, path: f.path, sessions: f.sessions, handler: f.handler, passwords: f.limiter, tokens: nil,
	}
	cookie, csrf, _ := base.sessionWith(t, "alice", "gone", faNow(), sessionauth.SignInPassword)
	gone := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), faCaller{
		headers: map[string]string{
			"Cookie": cookie.String(), "Sec-Fetch-Site": "same-origin", apiserver.CSRFHeader: csrf,
		},
		token: "", session: "", age: 0, noCSRF: false,
	})
	faWant(t, "a session of an unknown provider", gone, http.StatusForbidden, "mfa.fresh-step-required")

	apiserver.SetMFAForTest(f.handler.Handler, stepPolicy{on: true, err: errNoAnswer})

	if rec := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice")); rec.Code < 500 {
		t.Fatalf("redeem with no policy answer = %d, want a server error: %s", rec.Code, rec.Body)
	}

	if got := f.state(t); got.made {
		t.Fatal("the redeem made a first administrator with no fresh step")
	}

	apiserver.SetMFAForTest(f.handler.Handler, stepPolicy{on: false, err: nil})

	passed := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice"))
	faWant(t, "built-in MFA off", passed, http.StatusOK, "")
}

// personWithNoFactor is a gate of the second factor for a person with no factor.
type personWithNoFactor struct{ *fakeSecondFactor }

func (personWithNoFactor) HasFactor(context.Context, string) (bool, error) { return false, nil }

// TestRedeemNamesNoSignInThatCannotHelp: while built-in MFA is on, a local user
// with no factor gets no step from a new sign-in with the password. So the refusal
// tells the person to enroll a passkey and names no path of a sign-in.
func TestRedeemNamesNoSignInThatCannotHelp(t *testing.T) {
	t.Parallel()

	f := newFAFixture(t)
	code := f.offer(t)

	apiserver.SetMFAForTest(f.handler.Handler, stepPolicy{on: true, err: nil})
	apiserver.SetSecondFactorForTest(f.handler.Handler, personWithNoFactor{fakeSecondFactor: new(fakeSecondFactor)})

	base := accessFixture{
		store: f.store, path: f.path, sessions: f.sessions, handler: f.handler, passwords: f.limiter, tokens: nil,
	}
	cookie, csrf, _ := base.sessionWith(t, "alice", "local", faNow(), sessionauth.SignInPassword)

	rec := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), faCaller{
		headers: map[string]string{
			"Cookie": cookie.String(), "Sec-Fetch-Site": "same-origin", apiserver.CSRFHeader: csrf,
		},
		token: "", session: "", age: 0, noCSRF: false,
	})
	faWant(t, "a person with no factor", rec, http.StatusForbidden, "mfa.fresh-step-required")

	if body := rec.Body.String(); strings.Contains(body, "reauthenticate") ||
		!strings.Contains(body, "enroll a passkey") {
		t.Errorf("body = %s, want the enrollment of a passkey and no path of a sign-in", body)
	}
}

// TestStepsThatStayAreNotGated: the handler of this fixture runs with the
// setting freshAuthEnabled off. The first-administrator code asks for its step
// as before: a stale sign-in is refused with mfa.fresh-step-required, and a
// recent sign-in passes. The source of the route asks neither the policy nor
// a gated freshness check, so a later owner decision moves the route
// deliberately. The other steps that stay (the factor change and reset, the
// enrollment code and the break-glass proof) are not in this package: their
// tests are in the packages that hold them.
func TestStepsThatStayAreNotGated(t *testing.T) {
	t.Parallel()

	f := newFAFixture(t)
	code := f.offer(t)

	stale := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice").signedInAgo(48*time.Hour))
	faWant(t, "stale sign-in with the setting off", stale, http.StatusForbidden, "mfa.fresh-step-required")

	token := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asToken("boot"))
	faWant(t, "access token with the setting off", token, http.StatusForbidden, "mfa.fresh-step-required")

	fresh := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice"))
	faWant(t, "fresh sign-in with the setting off", fresh, http.StatusOK, "")

	source, err := packageSources.ReadFile("firstadmin.go")
	if err != nil {
		t.Fatalf("read the source of the route: %v", err)
	}

	for _, banned := range []string{"requireFresh(", "checkFreshAuth", "freshRequired", "freshPolicy", "withFreshness"} {
		if bytes.Contains(source, []byte(banned)) {
			t.Fatalf("firstadmin.go names %q: the redeem keeps its own step and does not take the policy", banned)
		}
	}

	// The change of the own password is a factor change. Its young sign-in
	// that replaces the current password does not ask the policy.
	users, err := packageSources.ReadFile("localusers.go")
	if err != nil {
		t.Fatalf("read the source of the password route: %v", err)
	}

	if bytes.Contains(users, []byte("checkFreshAuth")) ||
		!bytes.Contains(users, []byte(`req.CurrentPassword == "" && h.checkSignInFreshness(r) == nil`)) {
		t.Fatal("localusers.go: the password change must check the sign-in age with no policy")
	}
}

// TestFirstAdministratorRoutesAreNotIdempotent: no route takes an
// Idempotency-Key, so no stored answer can hold the code.
func TestFirstAdministratorRoutesAreNotIdempotent(t *testing.T) {
	t.Parallel()

	f := newFAFixture(t)

	// The description covers the routes of one prefix only, so the test reads
	// the route table: three routes, and each refuses the key.
	seen := 0

	for _, route := range f.handler.Routes() {
		if strings.HasPrefix(route.Path, faOfferPath) {
			seen++
		}
	}

	if seen != 3 {
		t.Fatalf("routes of the first administrator = %d, want 3", seen)
	}

	key := map[string]string{"Idempotency-Key": "same-key"}

	for range 2 {
		rec := f.send(t, http.MethodPost, faOfferPath, faOfferBody(faAlice), asToken("boot").with(key))
		faWant(t, "offer with a key", rec, http.StatusBadRequest, "request.idempotency-key-unsupported")
	}

	rec := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(faWrongCode), asSession("alice").with(key))
	faWant(t, "redeem with a key", rec, http.StatusBadRequest, "request.idempotency-key-unsupported")

	// Two offers make two codes: nothing is replayed.
	if one, two := f.offer(t), f.offer(t); one == two {
		t.Fatal("two offers gave the same code")
	}

	var records int

	row := f.sqlDB(t).QueryRowContext(t.Context(), "SELECT COUNT(*) FROM idempotency_records")
	if err := row.Scan(&records); err != nil {
		t.Fatalf("count the replay records: %v", err)
	}

	if records != 0 {
		t.Fatalf("replay records = %d, want 0", records)
	}
}

// TestCodeNeverLeaks: the code and its digest are in no log line, no audit
// entry, no error text and no stored row, except the digest in its own table
// until the code is spent. Every answer of the routes has Cache-Control:
// no-store.
func TestCodeNeverLeaks(t *testing.T) {
	t.Parallel()

	f := newFAFixture(t)

	rec := f.send(t, http.MethodPost, faOfferPath, faOfferBody(faAlice), asToken("boot"))
	faWant(t, "offer", rec, http.StatusCreated, "")

	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("offer Cache-Control = %q, want no-store", got)
	}

	var offered offerDoc

	decodeInto(t, rec.Body.String(), &offered)

	code := offered.Code
	digest := firstadmin.Code(code).Digest()

	texts := f.refusalTexts(t, code)
	texts = append(texts,
		f.send(t, http.MethodGet, faOfferPath, "", asToken("boot")).Body.String(),
		f.send(t, http.MethodGet, "/api/server/metrics", "", asToken("boot")).Body.String(),
	)

	f.wantCodeNowhere(t, "before the redeem", code)
	f.wantDigestOnlyInCodeTable(t, "before the redeem", digest)

	good := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), asSession("alice"))
	faWant(t, "redeem", good, http.StatusOK, "")

	texts = append(texts, good.Body.String(), f.log.text())

	f.wantCodeNowhere(t, "after the redeem", code)
	f.wantDigestNowhere(t, "after the redeem", digest)

	for _, text := range texts {
		if strings.Contains(text, code) || strings.Contains(text, digest) {
			t.Fatalf("an answer or the log holds the code or its digest: %s", text)
		}
	}

	f.wantEntriesClean(t, code, digest)
}

// refusalTexts sends the refusals that handle the code and returns the text of
// each answer. Each answer has Cache-Control: no-store.
func (f faFixture) refusalTexts(t *testing.T, code string) []string {
	t.Helper()

	reqs := []struct {
		who  faCaller
		body string
	}{
		{asSession("bob"), faCodeBody(code)},
		{asSession("alice"), faCodeBody(faWrongCode)},
		{asSession("alice").signedInAgo(24 * time.Hour), faCodeBody(code)},
		{asToken("alice"), faCodeBody(code)},
	}

	texts := make([]string, 0, len(reqs)+3)

	for _, c := range reqs {
		r := f.send(t, http.MethodPost, faRedeemPath, c.body, c.who)
		if r.Code < http.StatusBadRequest {
			t.Fatalf("a refusal answered %d", r.Code)
		}

		if r.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("refusal Cache-Control = %q", r.Header().Get("Cache-Control"))
		}

		texts = append(texts, r.Body.String())
	}

	return texts
}

// wantEntriesClean fails when an audit entry holds the code or its digest.
func (f faFixture) wantEntriesClean(t *testing.T, code, digest string) {
	t.Helper()

	entries := f.serverEntries(t, "")

	for i := range entries {
		text := fmt.Sprintf("%+v", entries[i])

		if strings.Contains(text, code) || strings.Contains(text, digest) {
			t.Fatalf("an audit entry holds the code or its digest: %s", text)
		}
	}
}

// wantCodeNowhere fails when a table holds the code.
func (f faFixture) wantCodeNowhere(t *testing.T, when, code string) {
	t.Helper()

	for name, text := range f.tableTexts(t) {
		if strings.Contains(text, code) {
			t.Fatalf("%s: table %s holds the code", when, name)
		}
	}
}

// wantDigestOnlyInCodeTable fails unless only the code table holds the digest.
func (f faFixture) wantDigestOnlyInCodeTable(t *testing.T, when, digest string) {
	t.Helper()

	var holders []string

	for name, text := range f.tableTexts(t) {
		if strings.Contains(text, digest) {
			holders = append(holders, name)
		}
	}

	if len(holders) != 1 || holders[0] != "first_administrator_codes" {
		t.Fatalf("%s: the digest is in the tables %v, want only first_administrator_codes", when, holders)
	}
}

// wantDigestNowhere fails when a table holds the digest.
func (f faFixture) wantDigestNowhere(t *testing.T, when, digest string) {
	t.Helper()

	for name, text := range f.tableTexts(t) {
		if strings.Contains(text, digest) {
			t.Fatalf("%s: table %s holds the digest", when, name)
		}
	}
}

// faDumpQueries is the fixed allowlist of the tables that tableTexts reads:
// the tables that could hold a code or its digest (the audit chain, the
// sessions, the grants, the keys of replay, the notifications and the two
// tables of the first administrator). Each value is a constant query. The
// key is the table name that a failure message shows.
func faDumpQueries() map[string]string {
	return map[string]string{
		"access_tkn":                "SELECT * FROM access_tokens",
		"audit_chain_state":         "SELECT * FROM audit_chain_state",
		"audit_chain_check":         "SELECT * FROM audit_chain_check",
		"audit_chain_mark":          "SELECT * FROM audit_chain_mark",
		"durable_operations":        "SELECT * FROM durable_operations",
		"durable_steps":             "SELECT * FROM durable_steps",
		"first_administrator":       "SELECT * FROM first_administrator",
		"first_administrator_codes": "SELECT * FROM first_administrator_codes",
		"grants":                    "SELECT * FROM grants",
		"idempotency_records":       "SELECT * FROM idempotency_records",
		"installation":              "SELECT * FROM installation",
		"local_user_resets":         "SELECT * FROM local_user_resets",
		"local_users":               "SELECT * FROM local_users",
		"notification_deliveries":   "SELECT * FROM notification_deliveries",
		"notifications":             "SELECT * FROM notifications",
		"object_context":            "SELECT * FROM object_context",
		"principals":                "SELECT * FROM principals",
		"sessions":                  "SELECT * FROM sessions",
		"sign_in_failures":          "SELECT * FROM sign_in_failures",
		"temp_admins":               "SELECT * FROM temp_admins",
	}
}

// tableTexts returns the text of every row of each table in faDumpQueries, by
// table name. It fails when the database lacks a table of the allowlist, so a
// renamed table cannot leave a hole in the check.
func (f faFixture) tableTexts(t *testing.T) map[string]string {
	t.Helper()

	conn := f.sqlDB(t)
	queries := faDumpQueries()
	out := make(map[string]string, len(queries))

	for name, query := range queries {
		out[name] = f.dumpQuery(t, conn, name, query)
	}

	return out
}

// dumpQuery returns every value of every row of the constant query as text.
func (f faFixture) dumpQuery(t *testing.T, conn *sql.DB, table, query string) string {
	t.Helper()

	rows, err := conn.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatalf("read table %s: %v", table, err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close rows: %v", closeErr)
		}
	}()

	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}

	var out strings.Builder

	for rows.Next() {
		out.WriteString(scanRowText(t, rows, len(columns)))
	}

	if err = rows.Err(); err != nil {
		t.Fatalf("read rows of %s: %v", table, err)
	}

	return out.String()
}

// scanRowText returns the values of the current row as one line of text.
func scanRowText(t *testing.T, rows *sql.Rows, width int) string {
	t.Helper()

	values := make([]any, width)

	pointers := make([]any, width)
	for i := range values {
		pointers[i] = &values[i]
	}

	if err := rows.Scan(pointers...); err != nil {
		t.Fatalf("scan a row: %v", err)
	}

	var out strings.Builder

	for _, v := range values {
		if b, ok := v.([]byte); ok {
			out.Write(b)
		} else {
			fmt.Fprint(&out, v)
		}

		out.WriteByte('|')
	}

	out.WriteByte('\n')

	return out.String()
}

// sqlDB opens a second connection to the database file of the fixture.
func (f faFixture) sqlDB(t *testing.T) *sql.DB {
	t.Helper()

	conn, err := sql.Open("sqlite3", f.path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	})

	return conn
}

// wantFailureRule fails unless the audit log holds a failure entry of the
// action of target that names rule.
func (f faFixture) wantFailureRule(t *testing.T, what, target, rule string) {
	t.Helper()

	action := string(identity.ActionServerOfferFirstAdministrator)
	if strings.HasPrefix(target, faRedeemPath) {
		action = string(identity.ActionCallerRedeemFirstAdministrator)
	}

	var seen []string

	entries := f.serverEntries(t, action)

	for i := range entries {
		if entries[i].Outcome != audit.OutcomeFailure {
			continue
		}

		for _, c := range entries[i].Changes {
			if c.Key != "rule" {
				continue
			}

			if c.New == rule {
				return
			}

			seen = append(seen, c.New)
		}
	}

	t.Fatalf("%s: no failure entry of %s names the rule %q (rules: %v)", what, action, rule, seen)
}

// newRouteFirstAdmin builds the first administrator service over st for the
// generic route tests.
func newRouteFirstAdmin(t *testing.T, st *sqlite.Store, principals *principal.Service) *firstadminsvc.Service {
	t.Helper()

	svc, err := firstadminsvc.New(firstadminsvc.Config{
		Store: st, Principals: principals, TempAdmins: st, Audit: audit.ServerStore(st), Now: faClock(),
		Random: rand.Reader, GrantID: func() string { return ident.NewID(access.GrantIDPrefix) },
		Window: func(context.Context) time.Duration { return session.DefaultFreshAuth },
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("first administrator service: %v", err)
	}

	return svc
}

// refuseFromNow makes the limiter refuse each later request, as an address
// with a spent failure budget does.
func (l *fakeLimiter) refuseFromNow() {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.refuse = true
}

// TestFirstAdministratorWrongCodeForm checks that the wrong code has the form
// of a code, so that only the value, not the form, makes the refusal.
func TestFirstAdministratorWrongCodeForm(t *testing.T) {
	t.Parallel()

	if !firstadmin.Code(faWrongCode).ValidForm() {
		t.Fatal("faWrongCode has the form of a code: want true, got false")
	}
}

// TestFirstAdministratorPrincipalRules sends each rule of CheckPrincipal, bare
// and wrapped, through the mapping of the route. Each rule has its own text,
// and an error that names no rule gets the text that lists all rules.
func TestFirstAdministratorPrincipalRules(t *testing.T) {
	t.Parallel()

	const code = errcode.FirstAdministratorPrincipalInvalid

	rows := []struct {
		name    string
		err     error
		message string
	}{
		{
			"not a person", firstadmin.ErrPrincipalNotPerson,
			"the principal is not a person of this installation: use the ID of an enabled person, not a service",
		},
		{
			"disabled", firstadmin.ErrPrincipalDisabled,
			"the principal is disabled: enable the person, or use the ID of an enabled person",
		},
		{
			"break-glass", firstadmin.ErrPrincipalBreakGlass,
			"the principal is a break-glass person: use the ID of a person who is not a break-glass person",
		},
		{
			"temporary administrator", firstadmin.ErrPrincipalTempAdmin,
			"the principal is a temporary administrator: use the ID of a person who is not a temporary administrator",
		},
		{
			"dev subject", firstadmin.ErrPrincipalDevSubject,
			"the principal has a dev: subject: use the ID of a person who signs in with a real identity provider",
		},
		{
			"bootstrap subject", firstadmin.ErrPrincipalBootstrapSubject,
			"the principal has the subject of the bootstrap administrator: use the ID of a person",
		},
		{
			"not live", firstadmin.ErrPrincipalNotLive,
			"the principal is not live: use the ID of an enabled person of this installation, " +
				"and sign in as that person to redeem",
		},
		{
			"no rule", firstadmin.ErrPrincipalInvalid,
			"this principal cannot be the first administrator: use the ID of an enabled person of this " +
				"installation, not a service, a break-glass person, a temporary administrator, or a dev: user",
		},
	}

	for _, tc := range rows {
		for _, err := range []error{tc.err, fmt.Errorf("check the principal: %w", tc.err)} {
			t.Run(tc.name+"/"+err.Error(), func(t *testing.T) {
				t.Parallel()

				checkWriteErrorRow(t, writeErrorRow{
					name: tc.name, err: err, status: http.StatusBadRequest, code: code, args: nil, message: tc.message,
				}, apiserver.FirstAdminErrorForTest(err))
			})
		}
	}
}
