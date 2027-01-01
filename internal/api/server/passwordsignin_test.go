package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Values of the LDAP sign-in tests of the handler.
const (
	ldapRouteID       = "corp-ldap"
	ldapRoutePath     = "/api/dustpan/v1/sign-in/providers/" + ldapRouteID + "/password"
	ldapRoutePassword = "right-password-of-alice"
	ldapRouteUUID     = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
)

// ldapRouteEnv is a sign-in env with the LDAP provider corp-ldap over a test
// directory, over TLS.
type ldapRouteEnv struct {
	providerEnv

	dir  *ldaptest.Server
	logs *bytes.Buffer
}

// newLDAPRouteEnv starts a test directory with the person alice and builds a
// sign-in env with the LDAP provider of that directory.
func newLDAPRouteEnv(t *testing.T) ldapRouteEnv {
	t.Helper()

	return newLDAPRouteEnvAt(t, "")
}

// storedRouteProvider returns the provider that a sign-in of newLDAPRouteEnvStored
// read.
func storedRouteProvider() *session.ProviderConfig {
	p := sessiontest.NewDirectoryConfig(ldapRouteID, "ldaps://dir.example.org")

	return &p
}

// newLDAPRouteEnvAt is newLDAPRouteEnv with the provider URL url. An empty
// url selects the ldaps URL of the test directory.
func newLDAPRouteEnvAt(t *testing.T, url string) ldapRouteEnv {
	t.Helper()

	return newLDAPRouteEnvStored(t, url, nil)
}

// newLDAPRouteEnvStored is newLDAPRouteEnvAt for a provider whose sign-in read the
// stored provider stored.
func newLDAPRouteEnvStored(t *testing.T, url string, stored *session.ProviderConfig) ldapRouteEnv {
	t.Helper()

	dir := ldaptest.Start(t)

	if url == "" {
		url = dir.LDAPSURL()
	}

	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapRouteUUID}}, UserName: "alice", Password: ldapRoutePassword,
	})

	logs := &bytes.Buffer{}

	m, err := ldapauth.NewMethod(ldapauth.Config{
		TLS:        tlspolicy.Policy{},
		Enabled:    func(context.Context) (bool, error) { return true, nil },
		AllowPlain: func(context.Context) (bool, error) { return false, nil },
		Now:        nil, Logger: slog.New(slog.NewTextHandler(logs, nil)), RootCAs: dir.CertPool(),
		ProviderID: ldapRouteID, URL: url, BindDN: ldaptest.ServiceDN, BaseDN: ldaptest.BaseDN,
		UserFilter: "(&(objectClass=person)(uid={user}))", UserNameAttribute: "uid", EmailAttribute: "",
		NameAttribute: "", BindPassword: session.NewPassword(dir.ServicePassword()),
		Subject:  ldapauth.SubjectEntryUUID,
		Disabled: ldapauth.Disabled{Attribute: "", Values: nil, Mask: 0},
		Groups: ldapauth.Groups{
			Source: ldapauth.GroupsOff, BaseDN: "", Filter: "", MemberAttribute: "", MemberOfAttribute: "",
			NameAttribute: "",
		},
		Egress:         egress.Rules{Allow: nil, LoopbackForTests: true},
		ConnectTimeout: 0, OperationTimeout: 0, GroupTimeout: 0, StartTLS: false,
	})
	if err != nil {
		t.Fatalf("NewMethod() = %v", err)
	}

	e := newProviderEnvWith(t, []apiserver.PasswordProvider{{
		Stored: stored,
		Method: m, ID: ldapRouteID, DisplayName: "Corp directory", AutoCreate: true, SubjectFailureLimit: 7,
		LDAP: apiserver.LDAPSettings{
			AllowedRanges:             nil,
			AllowedRangesFlag:         "",
			BindPasswordRef:           "",
			BindPasswordSet:           true,
			CABundle:                  "",
			URL:                       url,
			BindDN:                    ldaptest.ServiceDN,
			BaseDN:                    ldaptest.BaseDN,
			UserFilter:                "(&(objectClass=person)(uid={user}))",
			UserNameAttribute:         "uid",
			EmailAttribute:            "",
			NameAttribute:             "",
			Subject:                   "entryUUID",
			DisabledAttribute:         "",
			Groups:                    "off",
			GroupBaseDN:               "",
			GroupFilter:               "",
			GroupMemberAttribute:      "",
			GroupMemberOfAttribute:    "",
			GroupNameAttribute:        "",
			StartTLS:                  false,
			CAFile:                    "",
			DisabledMask:              "",
			DisabledValues:            nil,
			SubjectFailureLimit:       7,
			SubjectFailureLimitSource: "file",
		},
	}})

	return ldapRouteEnv{providerEnv: e, dir: dir, logs: logs}
}

// post sends a password sign-in with body to path, with no credential.
func (e ldapRouteEnv) post(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	return e.postWith(t, path, body, map[string]string{"Content-Type": "application/json"})
}

// postWith sends a password sign-in with body and headers to path, with no
// credential.
func (e ldapRouteEnv) postWith(t *testing.T, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	return rec
}

// signInBody returns the body of a password sign-in.
func signInBody(userName, password string) string {
	b, err := json.Marshal(map[string]string{"userName": userName, "password": password})
	if err != nil {
		panic(err)
	}

	return string(b)
}

// TestLDAPRouteSignsAPersonIn proves the success path: the right password
// over TLS gives 204, a console session cookie and a session of the subject
// of the entryUUID of the person.
func TestLDAPRouteSignsAPersonIn(t *testing.T) {
	t.Parallel()

	e := newLDAPRouteEnv(t)

	rec := e.post(t, ldapRoutePath, signInBody("alice", ldapRoutePassword))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("sign-in = %d %s, want 204", rec.Code, rec.Body.String())
	}

	cookie := cookieOf(rec, apiserver.SessionCookie)
	checkBrowserCookie(t, apiserver.SessionCookie, cookie, http.SameSiteStrictMode)

	// The password of a directory is a password alone.
	_, fact := readFresh(
		t,
		e.handler,
		cookie,
		wantAccessCookie(t, e.handler, "LDAP sign-in", rec),
	)
	if fact.FreshKind !=
		string(session.FreshPassword) ||
		fact.FreshAt == nil {
		t.Fatalf("fact = %+v, want the kind password", fact)
	}

	status, body := e.readSession(t, cookie)
	if status != http.StatusOK || body.Subject != ldapRouteID+":"+ldapRouteUUID || body.Provider != ldapRouteID {
		t.Fatalf("session = %d %+v, want the subject %s:%s", status, body, ldapRouteID, ldapRouteUUID)
	}

	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", rec.Header().Get("Referrer-Policy"))
	}
}

// ldapRefusal is one hostile request to the password route and its answer.
type ldapRefusal struct {
	name, path, body, code string
	status                 int
	// spends is the count of units of the password budget that the request
	// spends.
	spends int
}

// ldapRefusals are the hostile requests to the password route. Each refusal
// of a person, a name or a provider gets the same answer.
func ldapRefusals() []ldapRefusal {
	const failed = "sign-in.failed"

	otherPath := "/api/dustpan/v1/sign-in/providers/"

	return []ldapRefusal{
		{
			name: "wrong password", path: ldapRoutePath, body: signInBody("alice", "wrong-password"),
			code: failed, status: http.StatusUnauthorized, spends: 1,
		},
		{
			name: "unknown user", path: ldapRoutePath, body: signInBody("nobody", ldapRoutePassword),
			code: failed, status: http.StatusUnauthorized, spends: 1,
		},
		{
			name: "empty password", path: ldapRoutePath, body: signInBody("alice", ""),
			code: failed, status: http.StatusUnauthorized, spends: 1,
		},
		{
			name: "filter characters in the name", path: ldapRoutePath, body: signInBody("*)(uid=*", ldapRoutePassword),
			code: failed, status: http.StatusUnauthorized, spends: 1,
		},
		{
			name: "CR and LF in the name", path: ldapRoutePath, body: signInBody("alice\r\nadmin", ldapRoutePassword),
			code: failed, status: http.StatusUnauthorized, spends: 1,
		},
		{
			name: "unknown provider", path: otherPath + "nope/password", body: signInBody("alice", ldapRoutePassword),
			code: failed, status: http.StatusUnauthorized, spends: 1,
		},
		{
			name:   "ID of an OIDC provider",
			path:   otherPath + "corp/password",
			body:   signInBody("alice", ldapRoutePassword),
			code:   failed,
			status: http.StatusUnauthorized,
			spends: 1,
		},
		{
			name: "unknown field", path: ldapRoutePath, body: `{"userName":"alice","password":"x","admin":true}`,
			code: "request.body-invalid", status: http.StatusBadRequest, spends: 1,
		},
		{
			name: "oversized body", path: ldapRoutePath,
			body: signInBody("alice", strings.Repeat("a", 9*1024)), code: "request.body-too-large",
			status: http.StatusRequestEntityTooLarge, spends: 1,
		},
	}
}

// TestLDAPRouteRefusals sends each hostile request to the password route.
// Each one spends the password budget, sets no cookie, and gets an answer
// that holds no password and no text of the directory. The refusals of a
// person, a name and a provider have the same body. No log line of the
// method holds a password.
func TestLDAPRouteRefusals(t *testing.T) {
	t.Parallel()

	e := newLDAPRouteEnv(t)

	var failedBody string

	for _, tc := range ldapRefusals() {
		rec := checkLDAPRefusal(t, e, &tc)

		if rec.Code != http.StatusUnauthorized {
			continue
		}

		if failedBody == "" {
			failedBody = rec.Body.String()
		}

		if rec.Body.String() != failedBody {
			t.Fatalf("%s: answer %q differs from %q", tc.name, rec.Body.String(), failedBody)
		}
	}

	for _, secret := range []string{ldapRoutePassword, "wrong-password", e.dir.ServicePassword()} {
		if strings.Contains(e.logs.String(), secret) {
			t.Fatalf("a log line of the method holds a password: %s", e.logs.String())
		}
	}
}

// checkLDAPRefusal sends the request of tc and fails when its answer, its
// spend of the password budget or its content is not what tc wants.
func checkLDAPRefusal(t *testing.T, e ldapRouteEnv, tc *ldapRefusal) *httptest.ResponseRecorder {
	t.Helper()

	before := e.limiter.count()
	rec := e.post(t, tc.path, tc.body)

	if rec.Code != tc.status || errorCodeOf(t, rec.Body.String()) != tc.code {
		t.Fatalf("%s: answer = %d %s, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.status, tc.code)
	}

	if got := e.limiter.count() - before; got != tc.spends {
		t.Fatalf("%s: the request spent %d units of the budget, want %d", tc.name, got, tc.spends)
	}

	checkLDAPAnswerIsClean(t, e, tc.name, rec)

	return rec
}

// checkLDAPAnswerIsClean fails when rec sets a cookie, or holds a password,
// the text of the directory or a DN.
func checkLDAPAnswerIsClean(t *testing.T, e ldapRouteEnv, name string, rec *httptest.ResponseRecorder) {
	t.Helper()

	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("%s: the answer sets a cookie", name)
	}

	for _, text := range []string{ldapRoutePassword, e.dir.ServicePassword(), ldaptest.DiagnosticPrefix, "dc=example"} {
		if strings.Contains(rec.Body.String(), text) {
			t.Fatalf("%s: the answer %q holds %q", name, rec.Body.String(), text)
		}
	}
}

// TestLDAPRouteFullBudgetSendsNoBind proves that a full password budget
// refuses the sign-in with 429 before the handler reads the body, so the
// directory gets no request at all.
func TestLDAPRouteFullBudgetSendsNoBind(t *testing.T) {
	t.Parallel()

	e := newLDAPRouteEnv(t)

	e.limiter.mu.Lock()
	e.limiter.refuse = true
	e.limiter.mu.Unlock()

	rec := e.post(t, ldapRoutePath, signInBody("alice", ldapRoutePassword))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("sign-in = %d %s, want 429", rec.Code, rec.Body.String())
	}

	if n := e.dir.Connections(); n != 0 {
		t.Fatalf("the directory got %d connections, want 0", n)
	}
}

// TestLDAPRouteProviderWentOff proves that a provider that went off, or was deleted,
// just before the start of the session answers as a wrong password: 401 with the one
// text, one refused entry and one unit of the budget, and no session.
func TestLDAPRouteProviderWentOff(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		store  bool
		reason string
	}{
		"disabled": {true, signinsvc.ReasonProviderOff},
		"deleted":  {false, signinsvc.ReasonProviderBinding},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stored := storedRouteProvider()
			e := newLDAPRouteEnvStored(t, "", stored)

			if tc.store {
				e.storeDisabled(t, *stored)
			}

			before := e.limiter.count()
			rec := e.post(t, ldapRoutePath, signInBody("alice", ldapRoutePassword))

			if rec.Code != http.StatusUnauthorized || errorCodeOf(t, rec.Body.String()) != "sign-in.failed" ||
				!strings.Contains(rec.Body.String(), "The user name or the password is wrong.") ||
				len(rec.Result().Cookies()) != 0 {
				t.Fatalf("sign-in = %d %s, want 401 sign-in.failed with no cookie", rec.Code, rec.Body.String())
			}

			if got := e.limiter.count() - before; got != 1 {
				t.Errorf("the budget lost %d units, want 1", got)
			}

			e.wantRefusedSignIn(t, tc.reason)
		})
	}
}

// storeDisabled stores the provider p with its switch off.
func (e ldapRouteEnv) storeDisabled(t *testing.T, p session.ProviderConfig) {
	t.Helper()

	p.Enabled = false

	err := e.store.CreateProviderConfig(
		t.Context(),
		p,
		storetest.ServerChange(e.clock.Now(), session.ProviderRef(p.ID)),
		allowReach,
	)
	if err != nil {
		t.Fatalf("store the provider: %v", err)
	}
}

// wantRefusedSignIn checks that the only sign-in entry of a provider is a refusal with
// reason.
func (e ldapRouteEnv) wantRefusedSignIn(t *testing.T, reason string) {
	t.Helper()

	entries := slices.DeleteFunc(e.serverEntries(t), func(a audit.Entry) bool {
		return a.Action != session.ActionSignIn || !strings.HasPrefix(a.Object, "sign-in-provider:")
	})
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeFailure || !hasChange(&entries[0], "reason", reason) {
		t.Errorf("sign-in entries = %+v, want one refusal with %q", entries, reason)
	}
}

// hasChange reports whether e has the change key with the new value v.
func hasChange(e *audit.Entry, key, v string) bool {
	return slices.ContainsFunc(e.Changes, func(c audit.Change) bool { return c.Key == key && c.New == v })
}

// TestLDAPRouteDirectoryDown proves that a directory that does not answer
// gives 503, spends no unit of the password budget and gives no cookie.
func TestLDAPRouteDirectoryDown(t *testing.T) {
	t.Parallel()

	e := newLDAPRouteEnv(t)
	e.dir.Stop()

	before := e.limiter.count()

	rec := e.post(t, ldapRoutePath, signInBody("alice", ldapRoutePassword))
	if rec.Code != http.StatusServiceUnavailable || errorCodeOf(t, rec.Body.String()) != "sign-in.unavailable" {
		t.Fatalf("sign-in = %d %s, want 503 sign-in.unavailable", rec.Code, rec.Body.String())
	}

	if e.limiter.count() != before {
		t.Fatalf("the budget changed from %d to %d, want no change", before, e.limiter.count())
	}

	checkLDAPAnswerIsClean(t, e, "directory down", rec)
}

// TestLDAPRoutePlainURLNamesNoCause proves that a directory URL with no TLS to
// a host name, with the setting that allows plain connections off, gives 503 with
// the same text as a directory that does not answer. The caller is anonymous, so only
// the audit entry names the cause.
func TestLDAPRoutePlainURLNamesNoCause(t *testing.T) {
	t.Parallel()

	e := newLDAPRouteEnvAt(t, "ldap://ldap.example.com")

	before := e.limiter.count()

	rec := e.post(t, ldapRoutePath, signInBody("alice", ldapRoutePassword))
	if rec.Code != http.StatusServiceUnavailable || errorCodeOf(t, rec.Body.String()) != "sign-in.unavailable" {
		t.Fatalf("sign-in = %d %s, want 503 sign-in.unavailable", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	if !strings.Contains(body, "the sign-in provider is not available now") {
		t.Fatalf("answer %s, want the general text", body)
	}

	for _, text := range []string{"ldap", "TLS", "example.com", "egress"} {
		if strings.Contains(body, text) {
			t.Fatalf("answer %s holds %q", body, text)
		}
	}

	i := slices.IndexFunc(e.serverEntries(t), func(a audit.Entry) bool { return a.Action == session.ActionSignIn })
	if i < 0 {
		t.Fatal("no audit entry of the sign-in")
	}

	entry := e.serverEntries(t)[i]
	if entry.Outcome != audit.OutcomeFailure || !hasChange(&entry, "reason", signinsvc.ReasonDirectoryPlain) {
		t.Errorf("entry = %+v, want a refusal with the cause and the setting", entry)
	}
	if e.limiter.count() != before {
		t.Fatalf("the budget changed from %d to %d, want no change", before, e.limiter.count())
	}

	checkLDAPAnswerIsClean(t, e, "plain URL", rec)
}

// ldapListDoc is the list of the sign-in providers, in the LDAP tests.
type ldapListDoc struct {
	Providers []ldapListProvider `json:"providers"`
}

// ldapListProvider is a provider of ldapListDoc.
type ldapListProvider struct {
	LDAP   *ldapListSettings `json:"ldap"`
	ID     string            `json:"id"`
	Source string            `json:"source"`
	Mode   string            `json:"mode"`
}

// ldapListSettings are the LDAP settings of a provider of ldapListDoc.
type ldapListSettings struct {
	AllowedRanges             []string `json:"allowedRanges"`
	BindDN                    string   `json:"bindDn"`
	Subject                   string   `json:"subject"`
	Groups                    string   `json:"groups"`
	BindPasswordSet           bool     `json:"bindPasswordSet"`
	SubjectFailureLimit       int      `json:"subjectFailureLimit"`
	SubjectFailureLimitSource string   `json:"subjectFailureLimitSource"`
}

// checkLDAPListEntry fails when p is not the static LDAP provider with its
// effective settings.
func checkLDAPListEntry(t *testing.T, p *ldapListProvider) {
	t.Helper()

	if p.Source != "static" || p.Mode != "ldap" || p.LDAP == nil || p.LDAP.BindDN != ldaptest.ServiceDN ||
		p.LDAP.Subject != "entryUUID" || p.LDAP.Groups != "off" || !p.LDAP.BindPasswordSet ||
		p.LDAP.AllowedRanges == nil || len(p.LDAP.AllowedRanges) != 0 ||
		p.LDAP.SubjectFailureLimit != 7 || p.LDAP.SubjectFailureLimitSource != "file" {
		t.Fatalf("provider = %+v, want static ldap with its effective settings", p)
	}
}

// TestLDAPProviderListShowsNoPassword proves that the list of the sign-in
// providers shows the LDAP provider with its effective settings and the
// source static, and never the bind password.
func TestLDAPProviderListShowsNoPassword(t *testing.T) {
	t.Parallel()

	e := newLDAPRouteEnv(t)

	rec := e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}

	var list ldapListDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}

	found := false

	for i := range list.Providers {
		p := &list.Providers[i]
		if p.ID != ldapRouteID {
			continue
		}

		found = true

		checkLDAPListEntry(t, p)
	}

	if !found {
		t.Fatalf("list %s has no provider %s", rec.Body.String(), ldapRouteID)
	}

	if strings.Contains(rec.Body.String(), e.dir.ServicePassword()) {
		t.Fatal("the list holds the bind password")
	}
}

// TestLDAPRouteRefusesAnotherSite proves the check against login CSRF at the
// password route of a provider: a request that another site can send gets the
// answer of its own cause, no cookie, no spend of the budget and no
// connection to the directory, also with the right password. A request of the
// console signs in.
func TestLDAPRouteRefusesAnotherSite(t *testing.T) {
	t.Parallel()

	body := signInBody("alice", ldapRoutePassword)
	e := newLDAPRouteEnv(t)

	for _, tc := range hostileBodyRows() {
		before := e.limiter.count()

		rec := e.postWith(t, ldapRoutePath, body, tc.headers)
		tc.answer.check(t, tc.name, rec)

		if e.limiter.count() != before {
			t.Fatalf("%s: the refusal spent the budget", tc.name)
		}

		checkLDAPAnswerIsClean(t, e, tc.name, rec)
	}

	if n := e.dir.Connections(); n != 0 {
		t.Fatalf("the directory got %d connections from requests of another site, want 0", n)
	}

	rec := e.postWith(t, ldapRoutePath, body, map[string]string{
		"Content-Type": "application/json", "Origin": signInBase, "Sec-Fetch-Site": "same-origin",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("sign-in from the console = %d %s, want 204", rec.Code, rec.Body.String())
	}
}

// TestLDAPRouteOfAnotherSiteHasABoundedAudit proves the bound of the audit of
// the check against login CSRF on the password route of a provider. 50
// refusals of one client with 50 Origins write one denied entry for the
// configured provider, and 50 refusals with 50 other provider names write one
// denied entry for all of them. The caller cannot open a new key of the
// limiter with the path or the Origin. The address of the client is part of the
// key, so a second client has its own entries.
func TestLDAPRouteOfAnotherSiteHasABoundedAudit(t *testing.T) {
	t.Parallel()

	e := newLDAPRouteEnv(t)
	body := signInBody("alice", ldapRoutePassword)

	for i := range 50 {
		for _, path := range []string{ldapRoutePath, fmt.Sprintf("/api/dustpan/v1/sign-in/providers/p%d/password", i)} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", fmt.Sprintf("https://evil-%d.example", i))
			req.RemoteAddr = "198.51.100.1:4000"

			rec := httptest.NewRecorder()
			e.handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("refusal %d at %s = %d %s, want 403", i, path, rec.Code, rec.Body.String())
			}
		}
	}

	subjects := map[string]int{}

	entries := e.serverEntries(t)
	for i := range entries {
		en := &entries[i]
		if en.Outcome == audit.OutcomeDenied && en.Action == session.ActionSignIn &&
			strings.Contains(en.Reason, "another site") {
			subjects[en.Subject]++
		}
	}

	want := map[string]int{"sign-in:" + ldapRouteID: 1, "sign-in:password": 1}
	if !maps.Equal(subjects, want) {
		t.Fatalf("denied sign-in entries by subject = %v, want %v", subjects, want)
	}

	if n := e.dir.Connections(); n != 0 {
		t.Fatalf("the directory got %d connections, want 0", n)
	}
}

// TestLDAPRouteLocksAPersonAtTheConfiguredLimit proves that the limit of the
// provider reaches the lockout of the person: the env sets a limit of 7, not
// the default of 5. After 6 wrong passwords the right password signs in. After
// 7 wrong passwords the right password gets 401 with no cookie, and a refused
// sign-in entry holds the reason of the lock.
func TestLDAPRouteLocksAPersonAtTheConfiguredLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		failures int
		want     int
	}{
		{"one failure short of the limit", 6, http.StatusNoContent},
		{"at the limit", 7, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newLDAPRouteEnv(t)

			for i := range tc.failures {
				rec := e.post(t, ldapRoutePath, signInBody("alice", "wrong-password"))
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("failure %d = %d %s, want 401", i+1, rec.Code, rec.Body.String())
				}
			}

			checkRightPasswordAfterFailures(t, e, tc.failures, tc.want)
		})
	}
}

// checkRightPasswordAfterFailures signs in with the right password and checks
// the status. A refused sign-in has no cookie and a lock entry.
func checkRightPasswordAfterFailures(t *testing.T, e ldapRouteEnv, failures, want int) {
	t.Helper()

	rec := e.post(t, ldapRoutePath, signInBody("alice", ldapRoutePassword))
	if rec.Code != want {
		t.Fatalf("right password after %d failures = %d %s, want %d", failures, rec.Code, rec.Body.String(), want)
	}

	if want == http.StatusNoContent {
		return
	}

	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("a locked person got a cookie")
	}

	if !hasLockEntry(e.serverEntries(t)) {
		t.Fatalf("no refused sign-in entry holds the reason %q", signinsvc.ReasonSubjectLocked)
	}
}

// hasLockEntry reports whether an entry of a refused sign-in holds the reason
// of the lock of a person.
func hasLockEntry(entries []audit.Entry) bool {
	for i := range entries {
		en := &entries[i]
		if en.Action != session.ActionSignIn || en.Outcome != audit.OutcomeFailure {
			continue
		}

		for _, c := range en.Changes {
			if c.Key == "reason" && c.New == signinsvc.ReasonSubjectLocked {
				return true
			}
		}
	}

	return false
}

// TestPasswordRoutesAnswerTheSameRefusal proves that a wrong password on the
// route of a local user and on the route of a provider gets the same status
// and the same text, so that a person sees one answer for every password
// sign-in. Each route keeps its own error code.
func TestPasswordRoutesAnswerTheSameRefusal(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	createRouteLocalUser(t, f)

	local := publicPost(t, f, "/api/dustpan/v1/sign-in/password", `{"userName":"carol","password":"wrong-password"}`)

	e := newLDAPRouteEnv(t)
	ldap := e.post(t, ldapRoutePath, signInBody("alice", "wrong-password"))

	type answer struct {
		Message   string `json:"message"`
		ErrorCode string `json:"errorCode"`
		Code      int    `json:"code"`
	}

	var a, b answer

	if err := json.Unmarshal(local.Body.Bytes(), &a); err != nil {
		t.Fatalf("decode the local answer %q: %v", local.Body.String(), err)
	}

	if err := json.Unmarshal(ldap.Body.Bytes(), &b); err != nil {
		t.Fatalf("decode the LDAP answer %q: %v", ldap.Body.String(), err)
	}

	const text = "The user name or the password is wrong."

	if local.Code != http.StatusUnauthorized || ldap.Code != http.StatusUnauthorized ||
		a.Message != text || b.Message != text || a.Code != b.Code {
		t.Fatalf("answers = %d %+v and %d %+v, want 401 with %q on both routes", local.Code, a, ldap.Code, b, text)
	}

	if a.ErrorCode != "local-user.sign-in-failed" || b.ErrorCode != "sign-in.failed" {
		t.Fatalf("error codes = %q and %q, want the code of each route", a.ErrorCode, b.ErrorCode)
	}
}
