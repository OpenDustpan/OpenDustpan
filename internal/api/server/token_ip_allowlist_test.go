package server_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
)

// tokenListEnv is a sign-in env with a fresh session of the person and one
// own token of that person, with its secret.
type tokenListEnv struct {
	env    signInEnv
	sess   *http.Cookie
	id     string
	secret string
}

// newTokenListEnv makes the env, the session and the own token.
func newTokenListEnv(t *testing.T) tokenListEnv {
	t.Helper()

	e := newSignInEnv(t, true)
	sess := e.freshSignIn(t)

	made := e.postWithSession(t, sess, "/api/dustpan/v1/me/tokens", ownTokenBody())
	if made.Code != http.StatusCreated {
		t.Fatalf("create own token = %d %s", made.Code, made.Body.String())
	}

	var doc tokenDoc

	decodeInto(t, made.Body.String(), &doc)

	return tokenListEnv{env: e, sess: sess, id: doc.ID, secret: doc.Secret}
}

// ownList returns the path of the list of the own token.
func (l tokenListEnv) ownList() string { return "/api/dustpan/v1/me/tokens/" + l.id + "/ip-allowlist" }

// withSession sends method on target with the session.
func (l tokenListEnv) withSession(t *testing.T, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()

	return l.env.sendWithSession(t, method, l.sess, target, body)
}

// withToken sends method on target, made with the own token itself.
func (l tokenListEnv) withToken(t *testing.T, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+l.secret)
	// The address is inside each list that the tests store before a
	// request made with the token. The server layer in front of this
	// handler passes the client address to the token check.
	req = req.WithContext(accesstoken.WithTokenAddress(req.Context(), netip.MustParseAddr("10.1.2.3"), true))

	rec := httptest.NewRecorder()
	l.env.handler.ServeHTTP(rec, req)

	return rec
}

// listedToken is the part of a listed token that the tests read.
type listedToken struct {
	ID          string   `json:"id"`
	IPAllowlist []string `json:"ipAllowlist"`
}

// listedTokens is the part of a page of own tokens that the tests read.
type listedTokens struct {
	Tokens []listedToken `json:"tokens"`
}

// storedList reads the ipAllowlist of the own token through the own list
// route.
func (l tokenListEnv) storedList(t *testing.T) string {
	t.Helper()

	rec := l.withSession(t, http.MethodGet, "/api/dustpan/v1/me/tokens", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list own tokens = %d %s", rec.Code, rec.Body.String())
	}

	var page listedTokens

	decodeInto(t, rec.Body.String(), &page)

	for _, tok := range page.Tokens {
		if tok.ID == l.id {
			if tok.IPAllowlist == nil {
				t.Fatal("ipAllowlist is null, want a list")
			}

			return strings.Join(tok.IPAllowlist, ",")
		}
	}

	t.Fatalf("the own token %s is not in the list", l.id)

	return ""
}

// entries counts the audit entries of @server with action and outcome.
func (l tokenListEnv) entries(t *testing.T, action string, outcome audit.Outcome) int {
	t.Helper()

	n := 0

	all := l.env.serverEntries(t)
	for i := range all {
		if all[i].Action == action && all[i].Outcome == outcome {
			n++
		}
	}

	return n
}

// wantListAnswer fails the test unless rec answers status with the error code.
func wantListAnswer(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if rec.Code != status || (code != "" && !strings.Contains(rec.Body.String(), `"errorCode":"`+code+`"`)) {
		t.Fatalf("answer = %d %s, want %d %s", rec.Code, rec.Body.String(), status, code)
	}
}

// TestTokenIPAllowlistBadBodies is the hostile table of the HTTP layer for
// the body of a list change: each answers 400, stores no list and writes one
// failure entry.
func TestTokenIPAllowlistBadBodies(t *testing.T) {
	t.Parallel()

	many := make([]string, 0, 65)
	for i := range 65 {
		many = append(many, fmt.Sprintf(`"10.0.0.%d"`, i))
	}

	tests := []struct {
		name string
		body string
		code string
	}{
		{name: "no cidrs", body: `{}`, code: "request.body-invalid"},
		{name: "null cidrs", body: `{"cidrs":null}`, code: "request.body-invalid"},
		{name: "an unknown field", body: `{"cidrs":["10.0.0.0/8"],"x":1}`, code: "request.body-invalid"},
		{name: "not JSON", body: `cidrs`, code: "request.body-invalid"},
		{name: "an empty list", body: `{"cidrs":[]}`, code: "ip-allowlist.invalid-cidr"},
		{name: "a bad entry", body: `{"cidrs":["not-a-cidr"]}`, code: "ip-allowlist.invalid-cidr"},
		{name: "65 entries", body: `{"cidrs":[` + strings.Join(many, ",") + `]}`, code: "ip-allowlist.invalid-cidr"},
		{
			name: "a value over 4096 bytes", body: `{"cidrs":["` + strings.Repeat("a", 4097) + `"]}`,
			code: "ip-allowlist.invalid-cidr",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			l := newTokenListEnv(t)

			wantListAnswer(t, l.withSession(t, http.MethodPut, l.ownList(), tc.body), http.StatusBadRequest, tc.code)

			if got := l.storedList(t); got != "" {
				t.Fatalf("stored list = %q, want none", got)
			}

			if n := l.entries(t, "token:set-ip-allowlist", audit.OutcomeFailure); n != 1 {
				t.Fatalf("failure entries = %d, want 1", n)
			}
		})
	}
}

// TestTokenIPAllowlistRoutes is the table of the own routes: a set and a
// clear from a console session, a narrowing made with the token itself, and
// the guard that refuses a request made with the token itself that widens or
// removes its list. Each refusal keeps the list and writes one failure entry.
func TestTokenIPAllowlistRoutes(t *testing.T) {
	t.Parallel()

	l := newTokenListEnv(t)

	set := l.withSession(t, http.MethodPut, l.ownList(), `{"cidrs":["10.0.0.0/8"]}`)
	wantListAnswer(t, set, http.StatusOK, "")

	if !strings.Contains(set.Body.String(), `"ipAllowlist":["10.0.0.0/8"]`) {
		t.Fatalf("answer = %s, want the token with its list", set.Body.String())
	}

	narrow := l.withToken(t, http.MethodPut, l.ownList(), `{"cidrs":["10.1.0.0/16"]}`)
	wantListAnswer(t, narrow, http.StatusOK, "")

	for _, widen := range []struct {
		method, body string
	}{
		{http.MethodPut, `{"cidrs":["10.0.0.0/8"]}`},
		{http.MethodPut, `{"cidrs":["192.0.2.0/24"]}`},
		{http.MethodDelete, ""},
	} {
		wantListAnswer(t, l.withToken(t, widen.method, l.ownList(), widen.body),
			http.StatusForbidden, "ip-allowlist.widen-refused")

		if got := l.storedList(t); got != "10.1.0.0/16" {
			t.Fatalf("stored list after a refused %s = %q, want 10.1.0.0/16", widen.method, got)
		}
	}

	refused := l.entries(t, "token:set-ip-allowlist", audit.OutcomeFailure) +
		l.entries(t, "token:remove-ip-allowlist", audit.OutcomeFailure)
	if refused != 3 {
		t.Fatalf("failure entries = %d, want 3", refused)
	}

	wantListAnswer(t, l.withSession(t, http.MethodPut, l.ownList(), `{"cidrs":["0.0.0.0/0"]}`), http.StatusOK, "")
	wantListAnswer(t, l.withSession(t, http.MethodDelete, l.ownList(), ""), http.StatusNoContent, "")

	if got := l.storedList(t); got != "" {
		t.Fatalf("stored list after the delete = %q, want none", got)
	}

	if n := l.entries(t, "token:set-ip-allowlist", audit.OutcomeSuccess); n != 3 {
		t.Fatalf("set entries = %d, want 3", n)
	}

	if n := l.entries(t, "token:remove-ip-allowlist", audit.OutcomeSuccess); n != 1 {
		t.Fatalf("remove entries = %d, want 1", n)
	}
}

// TestTokenIPAllowlistServiceRouteIsOpaque proves that the service route
// answers the same 403 for a token that does not exist and for a personal
// token, and changes no list.
func TestTokenIPAllowlistServiceRouteIsOpaque(t *testing.T) {
	t.Parallel()

	l := newTokenListEnv(t)
	body := `{"cidrs":["10.0.0.0/8"]}`

	missing := l.withSession(t, http.MethodPut, "/api/server/service-tokens/tok-missing/ip-allowlist", body)
	personal := l.withSession(t, http.MethodPut, "/api/server/service-tokens/"+l.id+"/ip-allowlist", body)

	if missing.Code != http.StatusForbidden || personal.Code != missing.Code ||
		personal.Body.String() != missing.Body.String() {
		t.Fatalf("missing = %d %s, personal = %d %s, want the same 403",
			missing.Code, missing.Body.String(), personal.Code, personal.Body.String())
	}

	if got := l.storedList(t); got != "" {
		t.Fatalf("stored list = %q, want none", got)
	}
}
