package dustpan_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// errPortDown is a failure of a port of an embedder.
var errPortDown = errors.New("the port of the embedder is down")

// errConnectionEnd is the failure of a network call whose connection ended. It wraps
// io.EOF.
var errConnectionEnd = fmt.Errorf("ask the identity service: %w",
	&url.Error{Op: http.MethodPost, URL: "https://id.example/check", Err: io.EOF})

// reasonFailed is the reason of the entry of a second check that failed.
const reasonFailed = "a check failed after the request body"

// switchable is the authorizer and the authenticator of an embedder that a test can
// make fail. It allows each action until then.
type switchable struct {
	mu sync.Mutex
	// authorize and authenticate replace the answer when they are set.
	authorize    func(identity.Action) error
	authenticate func(identity.Principal) (identity.Principal, error)
}

func (s *switchable) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.authorize == nil {
		return nil
	}

	return s.authorize(action)
}

func (*switchable) ListObjects(
	_ context.Context, p identity.Principal, _ identity.Action,
) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

func (s *switchable) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	static, err := identity.NewStaticToken("admin", adminToken)
	if err != nil {
		return identity.Principal{}, fmt.Errorf("static token: %w", err)
	}

	p, err := static.AuthenticateToken(ctx, raw)
	if err != nil {
		return p, fmt.Errorf("authenticate: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.authenticate == nil {
		return p, nil
	}

	return s.authenticate(p)
}

func (s *switchable) set(
	authorize func(identity.Action) error, authenticate func(identity.Principal) (identity.Principal, error),
) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.authorize, s.authenticate = authorize, authenticate
}

// refuse returns an authorizer answer that gives err for each action.
func refuse(err error) func(identity.Action) error {
	return func(identity.Action) error { return err }
}

// asAdmin returns a request with the token of the operator, in the scheme of the API.
func asAdmin(t *testing.T, method, path string, body io.Reader) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+adminToken)

	if strings.HasPrefix(path, "/api/stacks/") {
		req.Header.Set("Authorization", "token "+adminToken)
	}

	return req
}

// endBody has no byte and runs during before its end.
func endBody(during func()) io.Reader {
	return &slowBody{first: strings.NewReader(""), last: strings.NewReader(""), during: during, once: sync.Once{}}
}

// bodyOf is the slow body of text.
func bodyOf(text string, during func()) io.Reader {
	if text == "" {
		return endBody(during)
	}

	return newSlowBody(text, during)
}

// endRoute is one route whose handler reads the end of the body in its own way.
type endRoute struct {
	// before makes what the write needs, and returns the path of the write.
	before func(*testing.T, recheckServer) string
	// state is the path that shows the effect of the write.
	state              string
	name, method, body string
	console            bool
}

func endRoutes() []endRoute {
	at := func(path string) func(*testing.T, recheckServer) string {
		return func(*testing.T, recheckServer) string { return path }
	}

	return []endRoute{
		{
			name: "pulumi import", method: http.MethodPost, state: "/api/stacks/acme/web/prod", console: false,
			before: func(t *testing.T, s recheckServer) string {
				t.Helper()

				made := s.do(
					asAdmin(t, http.MethodPost, "/api/stacks/acme/web", strings.NewReader(`{"stackName":"prod"}`)),
				)
				if made.Code != http.StatusOK {
					t.Fatalf("make the stack = %d %s", made.Code, made.Body)
				}

				return "/api/stacks/acme/web/prod/import"
			},
			body: `{"version":3,"deployment":{"manifest":{"time":"2026-01-01T00:00:00Z","magic":"","version":""}}}`,
		},
		{
			name: "group trust", method: http.MethodPut, state: "/api/server/groups", console: true, body: "",
			before: func(t *testing.T, s recheckServer) string {
				t.Helper()

				var group struct {
					ID string `json:"id"`
				}

				rec := s.must(
					t,
					s.console(t, http.MethodPost, "/api/server/groups", strings.NewReader(`{"name":"dev"}`)),
				)
				if err := json.Unmarshal(rec.Body.Bytes(), &group); err != nil || group.ID == "" {
					t.Fatalf("group answer: %v", err)
				}

				return "/api/server/groups/" + group.ID + "/trust"
			},
		},
		{
			name: "gate pack", method: http.MethodPost, state: "/api/dustpan/v1/namespaces/acme/gates", console: true,
			before: at("/api/dustpan/v1/namespaces/acme/gate-packs/change-plan/install"), body: "",
		},
		{
			name: "sharing rule", method: http.MethodPost, state: "/api/dustpan/v1/namespaces/acme/sharing-rules",
			console: false, before: at("/api/dustpan/v1/namespaces/acme/sharing-rules"),
			body: `{"consumer":"acme"}`,
		},
		{
			// The body goes through the memory budget of package bodygate.
			name: "http backend", method: http.MethodPost, state: "/tofu/state/acme/web", console: false,
			before: func(t *testing.T, s recheckServer) string {
				t.Helper()

				req := asAdmin(t, "LOCK", "/tofu/state/acme/web", strings.NewReader(`{"ID":"lock-1"}`))
				if rec := s.do(req); rec.Code != http.StatusOK {
					t.Fatalf("LOCK = %d %s", rec.Code, rec.Body)
				}

				return "/tofu/state/acme/web?ID=lock-1"
			},
			body: `{"version":4,"terraform_version":"1.9.0","serial":1,"lineage":"l-1","outputs":{},"resources":[]}`,
		},
	}
}

// request returns a request of the route with its credential.
func (route endRoute) request(t *testing.T, s recheckServer, method, path string, body io.Reader) *http.Request {
	t.Helper()

	if route.console {
		req := s.console(t, method, path, body)
		req.Header.Set("Idempotency-Key", "recheck-1")

		return req
	}

	return asAdmin(t, method, path, body)
}

// lostCheck is one route whose second check fails with cause, or passes with nil.
type lostCheck struct {
	cause error
	route endRoute
}

func (tc lostCheck) run(t *testing.T) {
	t.Helper()

	ports, route := new(switchable), tc.route
	s := route.server(t, ports)
	path := route.before(t, s)
	state := func() string {
		rec := s.do(route.request(t, s, http.MethodGet, route.state, http.NoBody))

		return fmt.Sprintf("%d %s", rec.Code, rec.Body)
	}
	before := state()

	rec := s.do(route.request(t, s, route.method, path, bodyOf(route.body, func() {
		if tc.cause != nil {
			ports.set(refuse(tc.cause), nil)
		}
	})))

	ports.set(nil, nil)

	if passes := rec.Code < http.StatusMultipleChoices; passes != (tc.cause == nil) {
		t.Errorf("answer = %d %s", rec.Code, rec.Body)
	}

	if changed := state() != before; changed != (tc.cause == nil) {
		t.Errorf("the write changed the state: %t, answer %d", changed, rec.Code)
	}

	if tc.cause == nil {
		s.wantNoRefusal(t)
	} else if e := s.wantOneRefusal(t); e.Outcome != audit.OutcomeFailure || e.Reason != reasonFailed ||
		e.Namespace != audit.ServerScope {
		t.Errorf("entry = %+v, want a failure of the installation", e)
	}
}

// wantNoRefusal checks that no entry of the server is a refusal or a failure.
func (s recheckServer) wantNoRefusal(t *testing.T) {
	t.Helper()

	if all := s.refusals(t); len(all) != 0 {
		t.Errorf("entries = %+v, want none", all)
	}
}

// wantOneRefusal returns the one entry of the server that is a refusal or a failure.
func (s recheckServer) wantOneRefusal(t *testing.T) audit.Entry {
	t.Helper()

	all := s.refusals(t)
	if len(all) != 1 {
		t.Fatalf("entries = %+v, want one", all)
	}

	return all[0]
}

// TestCheckThatLosesItsConnectionDuringTheBody proves that a second check whose error
// wraps io.EOF never looks like the end of the body, in each reader that looks for the
// end by itself. The same write with a good check has its effect.
func TestCheckThatLosesItsConnectionDuringTheBody(t *testing.T) {
	t.Parallel()

	for _, route := range endRoutes() {
		t.Run(route.name+"/good check", func(t *testing.T) {
			t.Parallel()
			lostCheck{cause: nil, route: route}.run(t)
		})
		t.Run(route.name+"/store", func(t *testing.T) {
			t.Parallel()
			lostCheck{cause: errPortDown, route: route}.run(t)
		})
		t.Run(route.name+"/ended", func(t *testing.T) {
			t.Parallel()
			lostCheck{cause: errConnectionEnd, route: route}.run(t)
		})
	}
}

// server returns the server of the route with ports. A route that needs no session gets
// the clock of the system, because an import checks its time window with that clock.
func (route endRoute) server(t *testing.T, ports *switchable) recheckServer {
	t.Helper()

	if route.console {
		return newRecheckServer(t, dustpan.WithAuthorizer(ports), dustpan.WithAuthenticator(ports))
	}

	return newPortsServer(t, ports)
}

// newPortsServer returns a server with ports, the namespace acme and no session.
func newPortsServer(t *testing.T, ports *switchable) recheckServer {
	t.Helper()

	st, blobs, authn := serverPortsAt(t, sqlitetest.Path(t))

	srv, err := dustpan.NewServer(append(fullServerOptions(t, st, blobs, authn),
		dustpan.WithAuthorizer(ports), dustpan.WithAuthenticator(ports))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	s := recheckServer{
		handler: startedHandler(t, srv), store: st, blobs: blobs, clock: nil,
		login: consoleLogin{cookie: nil, csrf: ""}, flush: srv.FlushDenials, secret: "", tokenID: "",
	}
	s.must(t, asAdmin(t, http.MethodPost, "/api/server/namespaces", strings.NewReader(`{"name":"acme"}`)))

	return s
}

// doPanicking sends req, whose handler can panic. The HTTP server ends the connection
// then, so no answer is a refusal too.
func (s recheckServer) doPanicking(t *testing.T, req *http.Request) {
	t.Helper()

	defer func() {
		if cause := recover(); cause != nil {
			t.Logf("the handler panicked: %v", cause)
		}
	}()

	if rec := s.do(req); rec.Code < http.StatusBadRequest {
		t.Errorf("answer = %d %s", rec.Code, rec.Body)
	}
}

// TestAuthenticatorThatChangesDuringTheBody proves that each cause of a token that is
// not good any more stops the write and has exactly one entry, also a cause that only
// the authenticator of an embedder gives, and a panic.
func TestAuthenticatorThatChangesDuringTheBody(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		during  func(identity.Principal) (identity.Principal, error)
		outcome audit.Outcome
		reason  string
	}{
		"no administrator": {
			during:  func(p identity.Principal) (identity.Principal, error) { p.Admin = false; return p, nil },
			outcome: audit.OutcomeDenied, reason: "the rights of the token changed before the end of the request body",
		},
		"refusal of the embedder": {
			during: func(identity.Principal) (identity.Principal, error) {
				return identity.Principal{}, fmt.Errorf("%w: the directory has no such person", identity.ErrUnauthenticated)
			},
			outcome: audit.OutcomeDenied, reason: "the caller lost its access before the end of the request body",
		},
		"store error": {
			during:  func(identity.Principal) (identity.Principal, error) { return identity.Principal{}, errPortDown },
			outcome: audit.OutcomeFailure, reason: reasonFailed,
		},
		"connection that ended": {
			during:  func(identity.Principal) (identity.Principal, error) { return identity.Principal{}, errConnectionEnd },
			outcome: audit.OutcomeFailure, reason: reasonFailed,
		},
		"panic": {
			during:  func(identity.Principal) (identity.Principal, error) { panic("the authenticator") },
			outcome: audit.OutcomeFailure, reason: "a check panicked after the request body",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ports := new(switchable)
			s := newPortsServer(t, ports)
			req := asAdmin(t, http.MethodPost, "/api/stacks/acme/web",
				newSlowBody(`{"stackName":"prod"}`, func() { ports.set(nil, tc.during) }))

			s.doPanicking(t, req)
			ports.set(nil, nil)

			if hasStack(t, s) {
				t.Error("the refused request made the stack")
			}

			if e := s.wantOneRefusal(t); e.Outcome != tc.outcome || e.Reason != tc.reason ||
				e.Subject != "admin" || e.Action != accesstoken.ActionAuthenticate {
				t.Errorf("entry = %+v, want %s %s", e, tc.outcome, tc.reason)
			}
		})
	}
}

// unlockedWrite is one state write whose caller may lose the right to write without
// the lock while the body arrives.
type unlockedWrite struct {
	locked, gone, passes bool
}

// lostUnlocked refuses the right to write without the lock and allows the rest.
func lostUnlocked(action identity.Action) error {
	if action == identity.ActionUnitWriteUnlocked {
		return fmt.Errorf("%w: the grant is gone", identity.ErrDenied)
	}

	return nil
}

func (tc unlockedWrite) run(t *testing.T) {
	t.Helper()

	const state = `{"version":4,"terraform_version":"1.9.0","serial":1,"lineage":"l-1","outputs":{},"resources":[]}`

	ports := new(switchable)
	s := newPortsServer(t, ports)
	path := allowUnlocked(t, s)

	if tc.locked {
		s.do(asAdmin(t, "LOCK", path, strings.NewReader(`{"ID":"lock-1"}`)))
		path += "?ID=lock-1"
	}

	rec := s.do(asAdmin(t, http.MethodPost, path, newSlowBody(state, func() {
		if tc.gone {
			ports.set(lostUnlocked, nil)
		}
	})))

	if hasState(t, s) != tc.passes {
		t.Errorf("the write changed the state: %t, answer %d %s", !tc.passes, rec.Code, rec.Body)
	}

	if tc.passes {
		s.wantNoRefusal(t)

		return
	}

	if e := s.wantOneRefusal(t); rec.Code != http.StatusForbidden || e.Outcome != audit.OutcomeDenied ||
		e.Action != string(identity.ActionUnitWriteUnlocked) || e.Namespace != "acme" {
		t.Errorf("answer = %d %s, entry = %+v", rec.Code, rec.Body, e)
	}
}

// TestUnlockedWriteThatLosesItsRightDuringTheBody proves that the right to write without
// the lock, which the server decides before the body, is decided again after it. A write
// under its own lock does not use the right and passes.
func TestUnlockedWriteThatLosesItsRightDuringTheBody(t *testing.T) {
	t.Parallel()

	t.Run("unlocked", func(t *testing.T) {
		t.Parallel()
		unlockedWrite{locked: false, gone: false, passes: true}.run(t)
	})
	t.Run("unlocked, right removed", func(t *testing.T) {
		t.Parallel()
		unlockedWrite{locked: false, gone: true, passes: false}.run(t)
	})
	t.Run("locked, right removed", func(t *testing.T) {
		t.Parallel()
		unlockedWrite{locked: true, gone: true, passes: true}.run(t)
	})
}

// allowUnlocked makes the workspace acme/web, turns writes without the lock on, and
// returns the path of its state.
func allowUnlocked(t *testing.T, s recheckServer) string {
	t.Helper()

	rec := s.do(asAdmin(t, http.MethodPost, "/api/v2/organizations/acme/workspaces",
		strings.NewReader(`{"data":{"type":"workspaces","attributes":{"name":"web"}}}`)))

	var made struct {
		Data json.RawMessage `json:"data"`
	}

	var workspace struct {
		ID string `json:"id"`
	}

	if err := errors.Join(json.Unmarshal(rec.Body.Bytes(), &made), json.Unmarshal(made.Data, &workspace)); err != nil ||
		workspace.ID == "" {
		t.Fatalf("make the workspace = %d %s", rec.Code, rec.Body)
	}

	for path, body := range map[string]string{
		"/api/dustpan/v1/namespaces/acme/override-switches":         `{"allowForcedWrites":true,"allowUnlockedWrites":true}`,
		"/api/v2/workspaces/" + workspace.ID + "/override-switches": `{"allow-forced-writes":true,"allow-unlocked-writes":true}`,
	} {
		if rec := s.do(asAdmin(t, http.MethodPut, path, strings.NewReader(body))); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s = %d %s", path, rec.Code, rec.Body)
		}
	}

	return "/tofu/state/acme/web"
}

// revokeToken ends the token of the administrator.
func (s recheckServer) revokeToken(t *testing.T) {
	t.Helper()

	err := s.store.RevokeToken(t.Context(), s.tokenID, s.entry(accesstoken.TokenRef(consolePerson, s.tokenID)))
	if err != nil {
		t.Errorf("revoke: %v", err)
	}
}

// TestBasicCredentialsThatEndDuringTheBody proves that the second check knows the token
// that the http backend sends as a password.
func TestBasicCredentialsThatEndDuringTheBody(t *testing.T) {
	t.Parallel()

	for name, revoked := range map[string]bool{"good token": false, "revoked token": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newRecheckServer(t)
			s.lockState(t)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/tofu/state/acme/web?ID=lock-1",
				newSlowBody(recheckTokenRoutes()[0].body, func() {
					if revoked {
						s.revokeToken(t)
					}
				}))
			req.SetBasicAuth("tofu", s.secret)

			rec, want := s.do(req), http.StatusOK
			if revoked {
				want = http.StatusUnauthorized
			}

			if rec.Code != want || hasState(t, s) == revoked {
				t.Errorf("answer = %d %s, want %d", rec.Code, rec.Body, want)
			}

			if all := s.refusals(t); (len(all) == 1) != revoked {
				t.Errorf("entries = %+v", all)
			}
		})
	}
}

// packed returns text in the gzip format.
func packed(t *testing.T, text string) string {
	t.Helper()

	var out bytes.Buffer

	gz := gzip.NewWriter(&out)

	_, err := io.WriteString(gz, text)
	if err = errors.Join(err, gz.Close()); err != nil {
		t.Fatalf("compress: %v", err)
	}

	return out.String()
}

// TestCompressedBodyThatLosesItsRightDuringTheBody proves that the reader of a compressed body
// reads up to the end of the request, so the second check runs.
func TestCompressedBodyThatLosesItsRightDuringTheBody(t *testing.T) {
	t.Parallel()

	for name, removed := range map[string]bool{"good grant": false, "removed grant": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ports := new(switchable)
			s := newPortsServer(t, ports)
			route := endRoutes()[0]
			path := route.before(t, s)
			before := s.do(asAdmin(t, http.MethodGet, route.state, http.NoBody)).Body.String()

			req := asAdmin(t, http.MethodPost, path, newSlowBody(packed(t, route.body), func() {
				if removed {
					ports.set(refuse(identity.ErrDenied), nil)
				}
			}))
			req.Header.Set("Content-Encoding", "gzip")

			rec, want := s.do(req), http.StatusOK
			if removed {
				want = http.StatusForbidden
			}

			ports.set(nil, nil)

			after := s.do(asAdmin(t, http.MethodGet, route.state, http.NoBody)).Body.String()
			if rec.Code != want || (before == after) != removed {
				t.Errorf("answer = %d %s, want %d", rec.Code, rec.Body, want)
			}
		})
	}
}

// TestAddressThatLosesItsPlaceDuringTheBody proves that a change of the IP allowlist of
// the installation, and of the token, counts for a body that is on its way.
func TestAddressThatLosesItsPlaceDuringTheBody(t *testing.T) {
	t.Parallel()

	const elsewhere = "203.0.113.0/24"

	for name, tc := range map[string]struct {
		during func(*testing.T, recheckServer)
		reason string
	}{
		"nothing": {during: func(*testing.T, recheckServer) {}, reason: ""},
		"installation": {
			during: func(t *testing.T, s recheckServer) {
				t.Helper()
				dustpan.SeedInstallationList(t, s.store, elsewhere)
			},
			reason: "the client address is outside an IP allowlist",
		},
		"token": {
			during: func(t *testing.T, s recheckServer) {
				t.Helper()

				rec := s.do(s.console(t, http.MethodPut, "/api/dustpan/v1/me/tokens/"+s.tokenID+"/ip-allowlist",
					strings.NewReader(`{"cidrs":["`+elsewhere+`"]}`)))
				if rec.Code >= http.StatusMultipleChoices {
					t.Errorf("set the list of the token = %d %s", rec.Code, rec.Body)
				}
			},
			reason: "the client address is outside the IP allowlist of the token after the request body",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newListedServer(t)
			route := recheckTokenRoutes()[2]
			rec := route.send(t, s, func() { tc.during(t, s) })

			// The reads below come from the same address.
			dustpan.SeedInstallationList(t, s.store, dustpan.OpenInstallationList)

			refused := tc.reason != ""
			if route.made(t, s) == refused || (rec.Code == http.StatusForbidden) != refused {
				t.Errorf("answer = %d %s", rec.Code, rec.Body)
			}

			if !refused {
				s.wantNoRefusal(t)

				return
			}

			if e := s.wantOneRefusal(t); e.Outcome != audit.OutcomeDenied || !strings.Contains(e.Reason, tc.reason) {
				t.Errorf("entry = %+v, want %s", e, tc.reason)
			}
		})
	}
}

// newListedServer returns a server with IP allowlists, whose list admits each address.
func newListedServer(t *testing.T) recheckServer {
	t.Helper()

	st, blobs, authn := serverPortsAt(t, sqlitetest.Path(t))
	dustpan.SeedInstallationList(t, st, dustpan.OpenInstallationList)

	return recheckServerOn(t, st, blobs, authn,
		dustpan.WithIPAllowlists(true), dustpan.WithIPAllowlistStore(st))
}

// TestListsEnabledDuringTheBody checks that a restricted token cannot write when
// the installation turns on the lists while the body arrives.
func TestListsEnabledDuringTheBody(t *testing.T) {
	t.Parallel()

	st, blobs, authn := serverPortsAt(t, sqlitetest.Path(t))
	dustpan.SeedInstallationList(t, st, dustpan.OpenInstallationList)
	dustpan.SeedInstallationSetting(t, st, ipallow.SettingEnabled, "true")
	s := recheckServerOn(t, st, blobs, authn, dustpan.WithIPAllowlistStore(st))
	setList := s.do(s.console(t, http.MethodPut, "/api/dustpan/v1/me/tokens/"+s.tokenID+"/ip-allowlist",
		strings.NewReader(`{"cidrs":["203.0.113.0/24"]}`)))
	if setList.Code != http.StatusOK {
		t.Fatalf("set the list of the token = %d", setList.Code)
	}
	dustpan.SeedInstallationSetting(t, st, ipallow.SettingEnabled, "false")

	route := recheckTokenRoutes()[2]
	rec := route.send(t, s, func() {
		dustpan.SeedInstallationSetting(t, st, ipallow.SettingEnabled, "true")
	})
	if rec.Code != http.StatusForbidden {
		t.Errorf("answer = %d %s, want 403", rec.Code, rec.Body)
	}
	if route.made(t, s) {
		t.Error("the refused request made the stack")
	}
	if e := s.wantOneRefusal(t); e.Outcome != audit.OutcomeDenied ||
		e.Reason != "the IP allowlist switch changed before the end of the request body" {
		t.Errorf("entry = %+v, want a denial after the switch changed", e)
	}
}

// TestBootstrapEndsDuringTheBody checks a second lookup that gives the same
// administrator without the mark of a static token.
func TestBootstrapEndsDuringTheBody(t *testing.T) {
	t.Parallel()

	ports := new(switchable)
	s := newSetupServer(t, func(*identity.StaticToken) identity.Authenticator { return ports })
	handler := startedHandler(t, s.srv)
	req := asAdmin(t, http.MethodPost, firstAdminOffer, newSlowBody(setupOfferBody, func() {
		ports.set(nil, func(p identity.Principal) (identity.Principal, error) {
			var plain identity.Principal
			plain.Subject, plain.DisplayName, plain.Admin = p.Subject, p.DisplayName, p.Admin
			return plain, nil
		})
	}))
	rec := httptest.NewRecorder()
	before := len(s.entries(t))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("offer = %d, want 401", rec.Code)
	}
	if entries := s.entries(t); len(entries) != before+1 || entries[0].Outcome != audit.OutcomeDenied {
		t.Errorf("got %d new entries, want one denial", len(entries)-before)
	}
}
