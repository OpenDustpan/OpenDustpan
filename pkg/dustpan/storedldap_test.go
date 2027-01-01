package dustpan_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/internal/passwordref"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress/plainconn"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// Values of the tests of the stored LDAP providers.
const (
	storedProvidersPath = "/api/server/sign-in-providers"
	storedPasswordRef   = "env:" + passwordref.OwnPrefix + "CORP"
	storedRangesFlag    = "--stored-ldap-allowed-ranges"
	storedRefsFlag      = "--stored-ldap-password-refs"
)

// errNoTestPassword is the error of a reference with no password.
var errNoTestPassword = errors.New("no password")

// testPasswords gives the password of each listed reference to each directory of
// urls. A test can change a password while the server runs.
type testPasswords struct {
	values map[string]string
	// onRead runs at each read of a password: after the sign-in read the provider,
	// and before the bind.
	onRead func()
	urls   []string
	mu     sync.Mutex
}

func (p *testPasswords) Allows(url, ref string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	_, ok := p.values[ref]

	return ok && slices.Contains(p.urls, url)
}

func (p *testPasswords) Password(url, ref string) (session.Password, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.onRead != nil {
		p.onRead()
	}

	if p.values[ref] == "" || !slices.Contains(p.urls, url) {
		return session.NewPassword(""), errNoTestPassword
	}

	return session.NewPassword(p.values[ref]), nil
}

// set gives ref another password.
func (p *testPasswords) set(ref, password string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.values[ref] = password
}

// storedLDAPServer is a server with no LDAP provider of the configuration, except
// for static-ldap at another directory.
type storedLDAPServer struct {
	ldapServer

	store     *sqlite.Store
	passwords *testPasswords
	path      string
}

// newStoredLDAPServer starts a test directory with the person alice and a server.
// With WithLDAPLoopbackForTests in extra, the server may connect to the directory.
func newStoredLDAPServer(t *testing.T, extra ...dustpan.Option) storedLDAPServer {
	t.Helper()

	dir := ldaptest.Start(t)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{
			"entryUUID":     {ldapAliceUUID},
			"accountStatus": {"blocked"},
		},
		UserName: "alice",
		Password: ldapAlicePassword,
	})

	logs := &syncBuffer{mu: sync.Mutex{}, buf: strings.Builder{}}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{
		AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil,
	}))
	passwords := &testPasswords{
		values: map[string]string{storedPasswordRef: dir.ServicePassword()},
		urls: []string{
			dir.LDAPSURL(), dir.PlainURL(), dir.PlainNameURL(), "ldaps://dir.example.org", "ldaps://10.20.0.1",
		},
		mu: sync.Mutex{}, onRead: nil,
	}

	static := ldapProvider()
	static.ID, static.URL = "static-ldap", "ldaps://static.example.org"

	path := sqlitetest.Path(t)

	st, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	opts := append(auditSinkServerOptions(t, st),
		dustpan.WithSettings(st.SettingStore(), plainconn.SettingDeclarations(), nil),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithLogger(logger), dustpan.WithLDAPProvider(static),
		dustpan.WithStoredLDAP(dustpan.StoredLDAP{
			Passwords: passwords, AllowedRanges: []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")},
		}))

	srv, err := dustpan.NewServer(append(opts, extra...)...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	return storedLDAPServer{
		handler: srv.Handler(), settings: st.SettingStore(), dir: dir, logs: logs,
		store: st, passwords: passwords, path: path,
	}
}

// directoryBody returns the settings of the test directory with each change of
// changes. A nil value removes the field.
func (s storedLDAPServer) directoryBody(changes map[string]any) map[string]any {
	body := map[string]any{
		"url": s.dir.LDAPSURL(), "bindDn": ldaptest.ServiceDN, "bindPasswordRef": storedPasswordRef,
		"baseDn": ldaptest.BaseDN, "userFilter": "(uid={user})", "caBundle": string(s.dir.CertificatePEM()),
	}
	maps.Copy(body, changes)
	maps.DeleteFunc(body, func(_ string, v any) bool { return v == nil })

	return body
}

// withReference returns the change of a directory to a listed URL and the reference
// ref.
func withReference(ref string) map[string]any {
	return map[string]any{"url": "ldaps://dir.example.org", "bindPasswordRef": ref}
}

// admin sends body as the static administrator and returns the answer.
func (s storedLDAPServer) admin(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")

	return s.serve(req)
}

// create makes the stored provider dir-ldap with the changes of the directory.
func (s storedLDAPServer) create(t *testing.T, changes map[string]any) *httptest.ResponseRecorder {
	t.Helper()

	return s.admin(t, http.MethodPost, storedProvidersPath,
		map[string]any{"id": "dir-ldap", "mode": "ldap", "ldap": s.directoryBody(changes)})
}

// wantBody checks the status of rec and each text of its body.
func wantBody(t *testing.T, rec *httptest.ResponseRecorder, status int, texts ...string) {
	t.Helper()

	if rec.Code != status {
		t.Fatalf("answer = %d %s, want %d", rec.Code, rec.Body.String(), status)
	}

	for _, text := range texts {
		if !strings.Contains(rec.Body.String(), text) {
			t.Errorf("answer = %s, want it to hold %s", rec.Body.String(), text)
		}
	}
}

// TestLDAPProviderAccountRules checks that the stored settings reach the
// directory method, including the group read after the user bind.
func TestLDAPProviderAccountRules(t *testing.T) {
	t.Parallel()
	s := newStoredLDAPServer(t, dustpan.WithLDAPLoopbackForTests())
	s.dir.AddGroup(ldaptest.Group{Name: "ops", Users: []string{"alice"}, Groups: nil, Link: ldaptest.LinkBoth})
	wantBody(t, s.create(t, map[string]any{
		"groups": "memberOf", "groupBaseDn": ldaptest.GroupsDN,
		"groupMemberOfAttribute": "memberOf", "groupNameAttribute": "cn",
	}), http.StatusCreated)
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusNoContent)
	s.dir.SetFault(ldaptest.FaultGroupOtherEntry)
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusUnauthorized)
	s.dir.SetFault(ldaptest.FaultNone)
	wantBody(t, s.admin(t, http.MethodPatch, storedProvidersPath+"/dir-ldap", map[string]any{
		"version": 1,
		"ldap":    map[string]any{"disabledAttribute": "accountStatus", "disabledValues": []string{"blocked"}},
	}), http.StatusOK)
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusUnauthorized)
}

// TestLDAPProviderSignIn makes a stored LDAP provider through the API and signs
// alice in. It proves that each change applies to the next sign-in, and that no
// answer and no log line holds a password.
func TestLDAPProviderSignIn(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t, dustpan.WithLDAPLoopbackForTests())
	path := storedProvidersPath + "/dir-ldap"

	wantBody(
		t,
		s.create(t, nil),
		http.StatusCreated,
		`"mode":"ldap"`,
		`"source":"api"`,
		`"bindPasswordRef":"`+storedPasswordRef+`"`,
		`"bindPasswordSet":true`,
		`"subject":"entryUUID"`,
		`"groups":"off"`,
		`"allowedRanges":["10.20.0.0/16"]`,
		`"allowedRangesFlag":"`+storedRangesFlag+`"`,
		`"subjectFailureLimit":5`,
	)
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusNoContent)
	wantBody(t, s.signIn(t, "dir-ldap", ldapWrongPassword), http.StatusUnauthorized)

	// A new password of the service account applies at the next sign-in.
	s.passwords.set(storedPasswordRef, "old-password-of-the-service")
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusServiceUnavailable)
	s.passwords.set(storedPasswordRef, "")
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusServiceUnavailable)
	s.passwords.set(storedPasswordRef, s.dir.ServicePassword())
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusNoContent)

	// A certificate that the bundle does not hold refuses the sign-in.
	wantBody(
		t,
		s.admin(t, http.MethodPatch, path, map[string]any{"version": 1, "ldap": map[string]any{"caBundle": ""}}),
		http.StatusOK,
		`"version":2`,
	)
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusServiceUnavailable)

	wantBody(t, s.admin(t, http.MethodDelete, path, nil), http.StatusConflict, "1 principal", "disable")
	wantBody(t, s.admin(t, http.MethodPatch, path, map[string]any{"version": 2, "enabled": false}), http.StatusOK)
	wantBody(t, s.signIn(t, "dir-ldap", ldapAlicePassword), http.StatusUnauthorized)

	read := s.admin(t, http.MethodGet, storedProvidersPath, nil)
	wantBody(t, read, http.StatusOK, `"dir-ldap"`, `"static-ldap"`)

	for _, secret := range []string{s.dir.ServicePassword(), ldapAlicePassword, "old-password-of-the-service"} {
		if strings.Contains(read.Body.String(), secret) || strings.Contains(s.logs.String(), secret) {
			t.Error("an answer or a log line holds a password")
		}
	}
}

// TestLDAPProviderFixedDirectory proves that a change cannot set another
// directory or another subject attribute, that a rebind sets the URL of the
// stored provider, and that a deleted ID keeps its record.
func TestLDAPProviderFixedDirectory(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t)
	path := storedProvidersPath + "/dir-ldap"

	wantBody(t, s.create(t, map[string]any{"url": "LDAPS://Dir.example.org:636/"}), http.StatusCreated,
		`"url":"ldaps://dir.example.org"`)

	change := func(field string, v any) *httptest.ResponseRecorder {
		return s.admin(t, http.MethodPatch, path, map[string]any{"version": 1, "ldap": map[string]any{field: v}})
	}

	wantBody(t, change("url", "ldaps://evil.example.org"), http.StatusConflict, "/dir-ldap/rebind")
	wantBody(t, change("subject", "objectGUID"), http.StatusConflict, "entryUUID")

	second := map[string]any{"id": "second", "mode": "ldap", "ldap": s.directoryBody(map[string]any{
		"url": "ldaps://dir.example.org",
	})}
	wantBody(t, s.admin(t, http.MethodPost, storedProvidersPath, second), http.StatusConflict, "dir-ldap")

	rebind := func(url string) *httptest.ResponseRecorder {
		return s.admin(t, http.MethodPost, path+"/rebind", map[string]any{"url": url, "reason": "moved"})
	}

	wantBody(t, rebind("ldaps://10.30.0.1"), http.StatusBadRequest, storedRangesFlag)
	wantBody(t, rebind("ldaps://127.0.0.1"), http.StatusBadRequest, "loopback")
	wantBody(t, rebind("ldap://new.example.org"), http.StatusBadRequest, plainconn.SettingAllowPlainConnections)
	wantBody(t, rebind("ldaps://static.example.org"), http.StatusConflict, "static-ldap")
	wantBody(t, rebind("ldaps://unlisted.example.org"), http.StatusConflict, "provider.password-other-directory",
		storedRefsFlag, "dir-ldap")
	wantBody(t, rebind("ldaps://dir.example.org:1636"), http.StatusConflict, "provider.password-other-directory")
	wantBody(t, s.admin(t, http.MethodGet, path, nil), http.StatusOK, `"url":"ldaps://dir.example.org"`)
	wantBody(t, rebind("ldaps://10.20.0.1"), http.StatusOK)
	wantBody(t, s.admin(t, http.MethodGet, path, nil), http.StatusOK, `"url":"ldaps://10.20.0.1"`, `"version":2`)

	wantBody(t, s.admin(t, http.MethodDelete, path, nil), http.StatusNoContent)
	wantBody(t, s.create(t, map[string]any{"url": "ldaps://dir.example.org"}), http.StatusConflict)
	wantBody(t, s.create(t, map[string]any{"url": "ldaps://10.20.0.1"}), http.StatusCreated)
}

// TestLDAPProviderAPIHostile sends hostile settings. Each answer is a refusal, no
// provider is stored, and no connection starts.
func TestLDAPProviderAPIHostile(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t)

	cert := string(s.dir.CertificatePEM())
	key := "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"

	cases := map[string]struct {
		changes map[string]any
		text    string
	}{
		"plain URL": {
			map[string]any{"url": "ldap://dir.example.org"},
			plainconn.SettingAllowPlainConnections,
		},
		"loopback URL":         {map[string]any{"url": "ldaps://127.0.0.1"}, "loopback"},
		"plain loopback URL":   {map[string]any{"url": "ldap://127.0.0.1"}, "loopback"},
		"loopback URL, IPv6":   {map[string]any{"url": "ldaps://[::1]"}, "loopback"},
		"loopback URL, mapped": {map[string]any{"url": "ldaps://[::ffff:127.0.0.1]"}, "loopback"},
		"localhost":            {map[string]any{"url": "ldaps://localhost"}, "loopback"},
		"name below localhost": {map[string]any{"url": "ldaps://dir.LOCALHOST."}, "loopback"},
		"private address":      {map[string]any{"url": "ldaps://10.30.0.1"}, storedRangesFlag},
		"metadata address":     {map[string]any{"url": "ldaps://169.254.169.254"}, "ldap.url: "},
		"unspecified address":  {map[string]any{"url": "ldaps://0.0.0.0"}, "ldap.url: "},
		"short address":        {map[string]any{"url": "ldaps://127.1"}, "ldap.url: "},
		"decimal address":      {map[string]any{"url": "ldaps://2130706433"}, "ldap.url: "},
		"hexadecimal address":  {map[string]any{"url": "ldaps://0x7f000001"}, "ldap.url: "},
		"HTTP URL":             {map[string]any{"url": "https://dir.example.org"}, "ldap.url: "},
		"URL with a user": {
			map[string]any{"url": fakecred.URL("ldaps", "admin", "pw", "dir.example.org", "")},
			"ldap.url: ",
		},
		"URL with a path":           {map[string]any{"url": "ldaps://dir.example.org/dc=x"}, "ldap.url: "},
		"no URL":                    {map[string]any{"url": nil}, "ldap.url"},
		"mail as the subject":       {map[string]any{"subject": "mail"}, "objectGUID"},
		"nsUniqueId as the subject": {map[string]any{"subject": "nsUniqueId"}, "objectGUID"},
		"subject as the user name":  {map[string]any{"userNameAttribute": "entryUUID"}, "subject"},
		"range in the body":         {map[string]any{"allowedRanges": []string{"10.0.0.0/8"}}, "invalid"},
		"password in the body":      {map[string]any{"bindPassword": "secret"}, "invalid"},
		"URL of another directory":  {map[string]any{"url": "ldaps://unlisted.example.org"}, storedRefsFlag},
		"another port":              {map[string]any{"url": "ldaps://dir.example.org:1636"}, storedRefsFlag},
		"StartTLS for an LDAPS entry": {
			map[string]any{"url": "ldap://dir.example.org", "startTLS": true}, storedRefsFlag,
		},
		"variable of the server": {
			withReference("env:DUSTPAN_DATABASE"),
			storedRefsFlag,
		},
		"file outside the list": {
			withReference("file:/etc/shadow"),
			storedRefsFlag,
		},
		"reference in another case": {
			withReference("ENV:DUSTPAN_LDAP_PASSWORD_CORP"),
			storedRefsFlag,
		},
		"no reference":                 {map[string]any{"bindPasswordRef": nil}, "ldap.bindPasswordRef"},
		"filter with no user":          {map[string]any{"userFilter": "(uid=admin)"}, "filter"},
		"filter that does not compile": {map[string]any{"userFilter": "(uid={user}"}, "filter"},
		"filter over the limit": {
			map[string]any{"userFilter": "(uid={user}" + strings.Repeat("a", 1024) + ")"},
			"userFilter",
		},
		"DN that is not a DN":          {map[string]any{"baseDn": "people"}, "DN"},
		"DN with a line break":         {map[string]any{"bindDn": "cn=a\ncn=b"}, "ldap.bindDn"},
		"attribute that is not a name": {map[string]any{"emailAttribute": "mail)(uid=*"}, "attribute"},
		"group source":                 {map[string]any{"groups": "all"}, "group source"},
		"leading text":                 {map[string]any{"caBundle": "extra\n" + cert}, "ldap.caBundle"},
		"trailing text":                {map[string]any{"caBundle": cert + "extra"}, "ldap.caBundle"},
		"interleaved text":             {map[string]any{"caBundle": cert + "extra\n" + cert}, "ldap.caBundle"},
		"certificate header": {
			map[string]any{"caBundle": strings.Replace(cert, "\n", "\nExtra: text\n\n", 1)},
			"ldap.caBundle",
		},
		"private key in the bundle": {map[string]any{"caBundle": cert + key}, "ldap.caBundle"},
		"broken key in the bundle": {
			map[string]any{"caBundle": cert + "-----BEGIN PRIVATE KEY-----\n!!!"},
			"ldap.caBundle",
		},
		"bundle that is no PEM":            {map[string]any{"caBundle": "certificate"}, "ldap.caBundle"},
		"bundle over the limit":            {map[string]any{"caBundle": strings.Repeat("a", 64<<10+1)}, "65536"},
		"limit of 0":                       {map[string]any{"subjectFailureLimit": 0}, "ldap.subjectFailureLimit"},
		"limit of 101":                     {map[string]any{"subjectFailureLimit": 101}, "ldap.subjectFailureLimit"},
		"mask that is not a number":        {map[string]any{"disabledMask": "0x2"}, "ldap.disabledMask"},
		"disabled value with a line break": {map[string]any{"disabledValues": []string{"a\nb"}}, "ldap.disabledValues"},
	}

	conflict := map[string]bool{
		"URL of another directory": true, "another port": true, "StartTLS for an LDAPS entry": true,
		"variable of the server": true, "file outside the list": true, "reference in another case": true,
	}
	for name, tc := range cases {
		rec := s.create(t, tc.changes)
		want := http.StatusBadRequest
		if conflict[name] {
			want = http.StatusConflict
		}
		if rec.Code != want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body.String(), want)
		}

		if !strings.Contains(rec.Body.String(), tc.text) || strings.Contains(rec.Body.String(), "PRIVATE KEY") {
			t.Errorf("%s: %s, want it to hold %q", name, rec.Body.String(), tc.text)
		}
	}

	// A field of another mode, an ID of the configuration and a body with no
	// settings are refused too.
	named := map[string]any{"url": "ldaps://dir.example.org"}
	bodies := map[string]struct {
		body   map[string]any
		status int
	}{
		"client secret": {
			map[string]any{"id": "a", "mode": "ldap", "clientSecret": "x", "ldap": s.directoryBody(nil)},
			400,
		},
		"issuer":      {map[string]any{"id": "a", "mode": "ldap", "issuer": "x", "ldap": s.directoryBody(nil)}, 400},
		"no settings": {map[string]any{"id": "a", "mode": "ldap"}, 400},
		"static ID":   {map[string]any{"id": "static-ldap", "mode": "ldap", "ldap": s.directoryBody(named)}, 409},
		"reserved ID": {map[string]any{"id": "local", "mode": "ldap", "ldap": s.directoryBody(nil)}, 400},
		"OIDC with LDAP": {
			map[string]any{
				"id":           "a",
				"issuer":       "https://i.example",
				"clientID":     "a",
				"clientSecret": "b",
				"ldap":         s.directoryBody(nil),
			},
			400,
		},
	}

	for name, tc := range bodies {
		if rec := s.admin(t, http.MethodPost, storedProvidersPath, tc.body); rec.Code != tc.status {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body.String(), tc.status)
		}
	}

	if list, err := s.store.ListProviderConfigs(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("stored providers = %+v, %v; want none", list, err)
	}

	if n := s.dir.Connections(); n != 0 {
		t.Errorf("%d connections to the directory, want none", n)
	}
}

// TestLDAPProviderBundleLimit proves that a bundle of exactly 64 KiB passes the
// create and the change also when each byte of its fill needs an escape in JSON,
// and that a larger body answers 413.
func TestLDAPProviderBundleLimit(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t)
	cert := string(s.dir.CertificatePEM())
	bundle := cert + strings.Repeat("\n", 64<<10-len(cert))

	wantBody(t, s.create(t, map[string]any{"url": "ldaps://dir.example.org", "caBundle": bundle}), http.StatusCreated)

	change := func(bundle string) *httptest.ResponseRecorder {
		return s.admin(t, http.MethodPatch, storedProvidersPath+"/dir-ldap", map[string]any{
			"version": 1, "ldap": map[string]any{"caBundle": bundle},
		})
	}

	large := strings.Repeat("\n", 128<<10)
	wantBody(t, change(large), http.StatusRequestEntityTooLarge)
	wantBody(t, s.create(t, map[string]any{"caBundle": large}), http.StatusRequestEntityTooLarge)
	wantBody(t, change("\n"+bundle[:len(bundle)-1]), http.StatusOK)
}

// TestLDAPProviderStartWithAStoredDirectory proves that a start with a provider of
// the configuration at the directory of a stored provider is refused, and that the
// error names both IDs.
func TestLDAPProviderStartWithAStoredDirectory(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t)
	p := s.storeDirectory(t, nil)

	static := ldapProvider()
	static.ID, static.URL = "second-ldap", s.dir.LDAPSURL()

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, s.store),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithLDAPProvider(static))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	err = srv.Start(t.Context())
	if err == nil || !errors.Is(err, session.ErrDirectoryInUse) || !strings.Contains(err.Error(), "second-ldap") ||
		!strings.Contains(err.Error(), p.ID) {
		t.Fatalf("start = %v, want ErrDirectoryInUse with second-ldap and %s", err, p.ID)
	}
}

// TestLDAPProviderRebindDuringTheSignIn rebinds the provider, or changes its record,
// after the sign-in read it and before the bind. The old directory accepts the
// password, and the sign-in still makes no person and no session.
func TestLDAPProviderRebindDuringTheSignIn(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change func(t *testing.T, s storedLDAPServer, p *session.ProviderConfig)
		reason string
	}{
		"rebind": {func(t *testing.T, s storedLDAPServer, p *session.ProviderConfig) {
			t.Helper()

			r, err := dirrebind.New(p.ID, "ldaps://dir.example.org", "", "moved", time.Unix(5, 0))
			if err != nil {
				t.Errorf("new rebind: %v", err)
			}

			_, err = s.store.RebindDirectory(t.Context(), r, storetest.ServerChange(time.Unix(5, 0), session.ProviderRef(p.ID)),
				func(context.Context, principal.GroupReads, []string, []string) error { return nil })
			if err != nil {
				t.Errorf("rebind: %v", err)
			}
		}, "sign-in provider changed during the sign-in"},
		"change the record": {func(t *testing.T, s storedLDAPServer, p *session.ProviderConfig) {
			t.Helper()
			p.Version++
			p.UpdatedAt = p.UpdatedAt.Add(time.Second)
			p.DisplayName = "new name"
			entry := storetest.ServerChange(p.UpdatedAt, session.ProviderRef(p.ID))
			allow := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
			if err := s.store.UpdateProviderConfig(t.Context(), *p, entry, nil, allow); err != nil {
				t.Errorf("update: %v", err)
			}
		}, "sign-in provider changed during the sign-in"},
		"no change": {func(*testing.T, storedLDAPServer, *session.ProviderConfig) {}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkSignInDuring(t, tc.change, tc.reason)
		})
	}
}

// checkSignInDuring signs alice in while change runs between the read of the provider
// and the bind. With a reason, the sign-in is refused with it, else it succeeds.
func checkSignInDuring(
	t *testing.T, change func(*testing.T, storedLDAPServer, *session.ProviderConfig), reason string,
) {
	t.Helper()

	s := newStoredLDAPServer(t, dustpan.WithLDAPLoopbackForTests())
	p := s.storeDirectory(t, nil)
	s.passwords.onRead = func() { change(t, s, &p) }

	want := http.StatusNoContent
	if reason != "" {
		want = http.StatusUnauthorized
	}

	wantBody(t, s.signIn(t, p.ID, ldapAlicePassword), want)

	if len(s.dir.Binds()) == 0 {
		t.Error("no bind, want the old directory to accept the password")
	}

	_, err := s.store.GetPrincipalBySubject(t.Context(), session.SubjectPrefix(p.ID)+ldapAliceUUID)
	if found := err == nil; found != (reason == "") {
		t.Errorf("person of the sign-in found = %t, %v", found, err)
	}

	if reason != "" && !s.audited(t, "reason", reason) {
		t.Errorf("no audit entry has the reason %q", reason)
	}
}

// writeSettings writes settings in the row of the provider id, as another version
// of the server or a restored backup could.
func (s storedLDAPServer) writeSettings(t *testing.T, id, settings string) {
	t.Helper()

	s.exec(t, "UPDATE sign_in_providers SET directory_settings = ? WHERE provider_id = ?", settings, id)
}

// exec runs the statement query on the database of the server.
func (s storedLDAPServer) exec(t *testing.T, query string, args ...any) {
	t.Helper()

	conn, err := sql.Open("sqlite3", s.path)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	if _, err = conn.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("write the database: %v", err)
	}
}

// TestLDAPProviderDamagedSettings proves that settings that the server cannot read
// stop only their provider: the list and the read show it as refused, nobody signs
// in through it, an enable and a rebind are refused, and the disable works.
func TestLDAPProviderDamagedSettings(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t, dustpan.WithLDAPLoopbackForTests())
	p := s.storeDirectory(t, nil)
	path := storedProvidersPath + "/" + p.ID

	wantBody(t, s.create(t, map[string]any{"url": "ldaps://dir.example.org"}), http.StatusCreated)
	s.writeSettings(t, p.ID, `{"newField":"value-of-the-row"}`)

	for _, target := range []string{storedProvidersPath, path} {
		rec := s.admin(t, http.MethodGet, target, nil)
		wantBody(t, rec, http.StatusOK, `"id":"`+p.ID+`"`, `"settingsRefused":true`)

		if strings.Contains(rec.Body.String(), "value-of-the-row") {
			t.Errorf("the answer holds the settings: %s", rec.Body.String())
		}
	}

	wantBody(t, s.admin(t, http.MethodGet, storedProvidersPath, nil), http.StatusOK, `"id":"dir-ldap"`,
		`"settingsRefused":false`)
	// The budget of the address does not change, so the limiter bounds the audit
	// entries: one for each address.
	for range 3 {
		s.wantUnavailable(t, p.ID)
	}

	s.wantDenials(t, "sign-in:"+p.ID, "the server cannot read the settings of the sign-in provider")

	if n := s.dir.Connections(); n != 0 {
		t.Errorf("%d connections to the directory, want none", n)
	}

	rebind := map[string]any{"url": "ldaps://10.20.0.1", "reason": "moved"}
	wantBody(t, s.admin(t, http.MethodPost, path+"/rebind", rebind), http.StatusBadRequest)
	wantBody(t, s.admin(t, http.MethodPatch, path, map[string]any{"version": 1, "displayName": "x"}),
		http.StatusBadRequest)
	wantBody(t, s.admin(t, http.MethodPatch, path, map[string]any{"version": 1, "enabled": false}), http.StatusOK,
		`"enabled":false`)
	wantBody(t, s.admin(t, http.MethodPatch, path, map[string]any{"version": 2, "enabled": true}),
		http.StatusBadRequest)
}

// wantUnavailable checks that an anonymous sign-in through the provider id gets the
// general 503, and that its text tells no cause.
func (s storedLDAPServer) wantUnavailable(t *testing.T, id string) {
	t.Helper()

	rec := s.signIn(t, id, ldapAlicePassword)
	wantBody(t, rec, http.StatusServiceUnavailable, `"sign-in.unavailable"`, "is not available now")

	for _, cause := range []string{"settings", "read", "database", "directory", id} {
		if strings.Contains(rec.Body.String(), cause) {
			t.Errorf("answer = %s, want no cause %q", rec.Body.String(), cause)
		}
	}
}

// TestLDAPProviderStoreError proves that a sign-in whose provider the store cannot give
// gets the general 503 and writes one refused entry, and that another reason of the same
// client and route has its own entry.
func TestLDAPProviderStoreError(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t)

	wantBody(t, s.signIn(t, "none", ldapAlicePassword), http.StatusUnauthorized, "sign-in.failed")
	s.exec(t, "ALTER TABLE sign_in_providers RENAME TO sign_in_providers_away")

	for range 3 {
		s.wantUnavailable(t, "none")
	}

	s.exec(t, "ALTER TABLE sign_in_providers_away RENAME TO sign_in_providers")
	s.wantDenials(t, "sign-in:password", "the sign-in provider does not exist or is off",
		"the server cannot read the sign-in provider from its database")
}

// wantDenials checks that the refused sign-ins with the subject actor are one for each
// reason of want, in any order.
func (s storedLDAPServer) wantDenials(t *testing.T, actor string, want ...string) {
	t.Helper()

	var reasons []string

	entries := listServer(t, s.store)
	for i := range entries {
		if e := &entries[i]; e.Subject == actor && e.Outcome == audit.OutcomeDenied {
			reason, _, _ := strings.Cut(e.Reason, " on POST ")
			reasons = append(reasons, reason)
		}
	}

	slices.Sort(reasons)
	slices.Sort(want)

	if !slices.Equal(reasons, want) {
		t.Errorf("refusals of %q = %q, want %q", actor, reasons, want)
	}
}

// TestLDAPProviderUnknownSignIn proves that a sign-in through an ID with no provider,
// or through a provider that is off, answers as a wrong password and writes a refused
// entry. The entry never holds the ID of the path, and many IDs write one entry.
func TestLDAPProviderUnknownSignIn(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t)
	p := s.storeDirectory(t, nil)
	wantBody(
		t,
		s.admin(t, http.MethodPatch, storedProvidersPath+"/"+p.ID, map[string]any{"version": 1, "enabled": false}),
		http.StatusOK,
	)

	for _, id := range []string{"none-a", "none-b", p.ID} {
		wantBody(t, s.signIn(t, id, ldapAlicePassword), http.StatusUnauthorized, "sign-in.failed",
			"The user name or the password is wrong.")
	}

	s.wantDenials(t, "sign-in:password", "the sign-in provider does not exist or is off")
}

// TestLDAPProviderRefusedAddress proves that a host name that resolves to a
// refused address stops the sign-in before the bind, that the audit entry names
// the start flag, and that the answer to the person does not.
func TestLDAPProviderRefusedAddress(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t)

	p := s.storeDirectory(t, nil)

	rec := s.signIn(t, p.ID, ldapAlicePassword)
	wantBody(t, rec, http.StatusServiceUnavailable)

	if strings.Contains(rec.Body.String(), "stored-ldap") || len(s.dir.Binds()) != 0 {
		t.Errorf("answer = %s with binds %v, want no flag and no bind", rec.Body.String(), s.dir.Binds())
	}

	if !s.audited(t, "setting", storedRangesFlag) {
		t.Error("no audit entry names the start flag of the ranges")
	}
}

// TestLDAPProviderPasswordOnlyForItsDirectory reads rows of the store that the
// API refuses. The password of the service account goes only to the directory URL
// of its entry, and over a connection with no TLS only while the setting for plain
// connections is on.
func TestLDAPProviderPasswordOnlyForItsDirectory(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change  func(s storedLDAPServer, c *directoryconf.Settings)
		plain   string
		want    int
		binding bool
	}{
		"the listed directory": {func(storedLDAPServer, *directoryconf.Settings) {}, "", http.StatusNoContent, true},
		"another directory": {func(s storedLDAPServer, _ *directoryconf.Settings) {
			s.passwords.urls = []string{"ldaps://dir.example.org"}
		}, "true", http.StatusServiceUnavailable, false},
		"the same host with no TLS in the URL": {func(s storedLDAPServer, c *directoryconf.Settings) {
			s.passwords.urls, c.URL = []string{s.dir.LDAPSURL()}, s.dir.PlainNameURL()
		}, "true", http.StatusServiceUnavailable, false},
		"a listed ldap URL with StartTLS": {func(s storedLDAPServer, c *directoryconf.Settings) {
			c.URL, c.StartTLS = s.dir.PlainNameURL(), true
		}, "", http.StatusNoContent, true},
		"a listed ldap URL with no TLS": {func(s storedLDAPServer, c *directoryconf.Settings) {
			c.URL = s.dir.PlainNameURL()
		}, "", http.StatusServiceUnavailable, false},
		"a listed ldap URL with no TLS, setting on": {func(s storedLDAPServer, c *directoryconf.Settings) {
			c.URL = s.dir.PlainNameURL()
		}, "true", http.StatusNoContent, true},
		"a listed ldap URL with a loopback IP address": {func(s storedLDAPServer, c *directoryconf.Settings) {
			c.URL = s.dir.PlainURL()
		}, "", http.StatusNoContent, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newStoredLDAPServer(t, dustpan.WithLDAPLoopbackForTests())
			if tc.plain != "" {
				s.setPlain(t, tc.plain)
			}

			p := s.storeDirectory(t, func(c *directoryconf.Settings) { tc.change(s, c) })
			wantBody(t, s.signIn(t, p.ID, ldapAlicePassword), tc.want)

			if got := len(s.dir.Binds()) != 0; got != tc.binding {
				t.Errorf("binds = %v, want binds: %t", s.dir.Binds(), tc.binding)
			}
		})
	}
}

// TestLDAPProviderRebindShowsTheKeptGroups proves that the answer of a rebind has the
// number of the memberships that earlier sign-ins gave and that stay.
func TestLDAPProviderRebindShowsTheKeptGroups(t *testing.T) {
	t.Parallel()

	s := newStoredLDAPServer(t, dustpan.WithLDAPLoopbackForTests())
	p := s.storeDirectory(t, nil)
	wantBody(t, s.signIn(t, p.ID, ldapAlicePassword), http.StatusNoContent)

	person, err := s.store.GetPrincipalBySubject(t.Context(), session.SubjectPrefix(p.ID)+ldapAliceUUID)
	if err != nil {
		t.Fatalf("read the person: %v", err)
	}

	s.exec(t, `INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
		VALUES ('grp-a', 'a', 'a', 1, 1)`)
	s.exec(t, `INSERT INTO group_members (group_id, principal_id, added_at_ms, source, source_id)
		VALUES ('grp-a', ?, 1, 'ldap', ?)`, person.ID, p.ID)

	wantBody(t, s.admin(t, http.MethodPost, storedProvidersPath+"/"+p.ID+"/rebind",
		map[string]any{"url": "ldaps://10.20.0.1", "reason": "moved"}), http.StatusOK, `"keptMemberships":1`)
}

// TestLDAPProviderSaveReadsThePlainSetting proves that a create, a change and a rebind
// to settings with no TLS are refused while the setting for plain connections is off,
// and that each of them reads the setting itself. With the setting on, the list of the
// operator still binds the scheme.
func TestLDAPProviderSaveReadsThePlainSetting(t *testing.T) {
	t.Parallel()

	const url = "ldap://dir.example.org"

	path := storedProvidersPath + "/dir-ldap"
	noTLS := map[string]any{"url": url, "startTLS": false}

	for name, save := range map[string]func(t *testing.T, s storedLDAPServer) *httptest.ResponseRecorder{
		"create": func(t *testing.T, s storedLDAPServer) *httptest.ResponseRecorder {
			t.Helper()

			return s.create(t, noTLS)
		},
		"change": func(t *testing.T, s storedLDAPServer) *httptest.ResponseRecorder {
			t.Helper()
			wantBody(t, s.create(t, map[string]any{"url": url, "startTLS": true}), http.StatusCreated)

			return s.admin(t, http.MethodPatch, path, map[string]any{
				"version": 1, "ldap": map[string]any{"startTLS": false},
			})
		},
		"rebind": func(t *testing.T, s storedLDAPServer) *httptest.ResponseRecorder {
			t.Helper()
			wantBody(t, s.create(t, map[string]any{"url": "ldaps://10.20.0.1"}), http.StatusCreated)

			return s.admin(t, http.MethodPost, path+"/rebind", map[string]any{"url": url, "reason": "moved"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			off := newStoredLDAPServer(t)
			off.passwords.urls = append(off.passwords.urls, url)
			wantBody(t, save(t, off), http.StatusBadRequest, plainconn.SettingAllowPlainConnections, "provider.")

			on := newStoredLDAPServer(t)
			on.passwords.urls = append(on.passwords.urls, url)
			on.setPlain(t, "true")

			if rec := save(t, on); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
				t.Errorf("%s with the setting on = %d %s, want it to work", name, rec.Code, rec.Body.String())
			}
		})
	}

	// The list has only the entry with ldaps://.
	s := newStoredLDAPServer(t)
	s.setPlain(t, "true")
	wantBody(t, s.create(t, noTLS), http.StatusConflict, storedRefsFlag)
}

// TestLDAPProviderClearTextAudit proves that the entry of a change that turns StartTLS
// off names the old and the new value, and tells that the bind password now goes in
// clear text.
func TestLDAPProviderClearTextAudit(t *testing.T) {
	t.Parallel()

	const url = "ldap://dir.example.org"

	s := newStoredLDAPServer(t)
	s.passwords.urls = append(s.passwords.urls, url)
	s.setPlain(t, "true")

	wantBody(t, s.create(t, map[string]any{"url": url, "startTLS": true}), http.StatusCreated)
	wantBody(t, s.admin(t, http.MethodPatch, storedProvidersPath+"/dir-ldap", map[string]any{
		"version": 1, "ldap": map[string]any{"startTLS": false},
	}), http.StatusOK)

	got := map[string]string{}

	entries := listServer(t, s.store)
	for i := range entries {
		for _, c := range entries[i].Changes {
			if c.Old != nil && strings.HasPrefix(c.Key, "ldap.") {
				got[c.Key] = *c.Old + " to " + c.New
			}
		}
	}

	if len(got) != 2 || got["ldap.startTLS"] != "true to false" ||
		got["ldap.bindPasswordTransport"] != "TLS to clear text" {
		t.Errorf("changes = %v, want startTLS and the transport of the password", got)
	}
}

// TestLDAPProviderPasswordOfAnotherDirectory proves that a second provider with
// its own URL cannot use the listed reference of the first one: not at the create
// and not at a change of the reference.
func TestLDAPProviderPasswordOfAnotherDirectory(t *testing.T) {
	t.Parallel()

	const otherRef, otherURL = "env:" + passwordref.OwnPrefix + "OTHER", "ldaps://other.example.org"

	base := newStoredLDAPServer(t)
	s := base
	entries := entryPasswords{
		"ldaps://dir.example.org": storedPasswordRef, otherURL: otherRef,
	}
	s.handler = newEntryServer(t, base, entries)

	wantBody(t, s.create(t, map[string]any{"url": otherURL}), http.StatusConflict, storedRefsFlag)
	wantBody(t, s.create(t, map[string]any{"url": otherURL, "bindPasswordRef": otherRef}), http.StatusCreated)
	wantBody(t, s.admin(t, http.MethodPatch, storedProvidersPath+"/dir-ldap", map[string]any{
		"version": 1, "ldap": map[string]any{"bindPasswordRef": storedPasswordRef},
	}), http.StatusConflict, storedRefsFlag)
	wantBody(t, s.admin(t, http.MethodGet, storedProvidersPath+"/dir-ldap", nil), http.StatusOK,
		`"version":1`, `"bindPasswordRef":"`+otherRef+`"`, `"bindPasswordSet":true`)
}

// entryPasswords lists one reference for each directory URL.
type entryPasswords map[string]string

func (p entryPasswords) Allows(url, ref string) bool { return p[url] != "" && p[url] == ref }

func (entryPasswords) Password(string, string) (session.Password, error) {
	return session.NewPassword(""), errNoTestPassword
}

// newEntryServer returns the handler of a second server on the store of s, with
// the list passwords.
func newEntryServer(t *testing.T, s storedLDAPServer, passwords dustpan.LDAPPasswords) http.Handler {
	t.Helper()

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, s.store),
		dustpan.WithSettings(s.store.SettingStore(), plainconn.SettingDeclarations(), nil),
		dustpan.WithPublicURL("https://dustpan.example"),
		dustpan.WithStoredLDAP(dustpan.StoredLDAP{Passwords: passwords, AllowedRanges: nil}))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	return srv.Handler()
}

// storeDirectory writes the row of storedDirectory with the change into the store,
// as another version could write it: the API refuses a loopback URL. A nil change
// changes nothing.
func (s storedLDAPServer) storeDirectory(
	t *testing.T, change func(c *directoryconf.Settings),
) session.ProviderConfig {
	t.Helper()

	p := s.storedDirectory(t, change)

	allow := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
	err := s.store.CreateProviderConfig(
		t.Context(), p, storetest.ServerChange(p.CreatedAt, session.ProviderRef(p.ID)), allow,
	)
	if err != nil {
		t.Fatalf("store the provider: %v", err)
	}

	return p
}

// storedDirectory returns a stored provider at the address of the test directory,
// with the change of its settings.
func (s storedLDAPServer) storedDirectory(
	t *testing.T, change func(c *directoryconf.Settings),
) session.ProviderConfig {
	t.Helper()

	settings := &directoryconf.Settings{
		URL: s.dir.LDAPSURL(), Subject: "entryUUID", BindDN: ldaptest.ServiceDN, PasswordRef: storedPasswordRef,
		BaseDN: ldaptest.BaseDN, UserFilter: "(uid={user})", UserNameAttribute: "", EmailAttribute: "",
		NameAttribute: "", CABundle: string(s.dir.CertificatePEM()), DisabledAttribute: "", Groups: "off",
		GroupBaseDN: "", GroupFilter: "", GroupMemberAttribute: "", GroupMemberOfAttribute: "",
		GroupNameAttribute: "", DisabledValues: nil, DisabledMask: 0, SubjectFailureLimit: 5, StartTLS: false,
	}
	if change != nil {
		change(settings)
	}

	doc, err := settings.Document()
	if err != nil {
		t.Fatalf("encode the settings: %v", err)
	}

	at := time.Unix(1, 0)

	return session.ProviderConfig{
		CreatedAt:    at,
		UpdatedAt:    at,
		ID:           "old-row",
		Mode:         session.ModeLDAP,
		Issuer:       "",
		DisplayName:  "Old",
		ClientID:     "",
		SealedSecret: []byte{},
		Scopes:       nil,
		OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "", EmailClaim: "",
		},
		Directory:            doc,
		Version:              1,
		AutoCreate:           true,
		Enabled:              true,
		CASServerURL:         "",
		CASSubjectAttribute:  "",
		HeaderPreset:         "",
		HeaderName:           "",
		HeaderIssuer:         "",
		HeaderAudience:       "",
		HeaderKeyURL:         "",
		HeaderSignerARN:      "",
		HeaderClientID:       "",
		HeaderTrustedProxies: nil,
		Unreadable:           nil,
	}
}

// audited reports whether an entry of the server scope has the change key with the
// value v.
func (s storedLDAPServer) audited(t *testing.T, key, v string) bool {
	t.Helper()

	entries := listServer(t, s.store)
	for i := range entries {
		for _, c := range entries[i].Changes {
			if c.Key == key && c.New == v && entries[i].Outcome == audit.OutcomeFailure {
				return true
			}
		}
	}

	return false
}
