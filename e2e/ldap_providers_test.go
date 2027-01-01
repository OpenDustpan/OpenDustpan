//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/ldaptest"
)

// Values of the steps of the stored LDAP providers.
const (
	storedLDAPProvider = "partner-ldap"
	storedLDAPPath     = "/api/server/sign-in-providers"
	storedLDAPSubject  = storedLDAPProvider + ":" + ldapE2EUUID
)

// TestLDAPStoredProvider adds an LDAP provider through the API of the server
// binary, on each store. The operator allows one address and one password file with
// the flags. The step signs a person in, uses a personal token with the real CLIs,
// moves the provider to another directory with a rebind, disables it and checks
// that the provider cannot be deleted while it has a person.
func TestLDAPStoredProvider(t *testing.T) {
	t.Parallel()

	ip, ok := e2e.PrivateAddress()
	if !ok {
		t.Skip("this host has no private address that is not the loopback: the server binary refuses a directory " +
			"on the loopback")
	}

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	versions := e2e.Pulumi().Versions()
	if len(versions) == 0 {
		t.Fatal("the Pulumi versions of the e2e suite are empty")
	}
	cli := installOf(t, fetcher, e2e.Pulumi(), versions[0])
	tofu := installOf(t, fetcher, e2e.OpenTofu(), e2e.OpenTofu().Single())

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runStoredLDAPOnStore(t, cli, tofu, db, ip)
		})
	}
}

// installOf installs one version of tool.
func installOf(t *testing.T, fetcher *e2e.Fetcher, tool e2e.Tool, version string) e2e.Install {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), installLimit)
	defer cancel()

	cli, err := fetcher.Install(ctx, tool, version)
	if err != nil {
		t.Fatalf("install %s %s: %v", tool.Name, version, err)
	}

	return cli
}

// partnerDirectory starts a test directory on ip with the person alice.
func partnerDirectory(t *testing.T, ip net.IP) *ldaptest.Server {
	t.Helper()

	dir := ldaptest.StartOn(t, ip)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapE2EUUID}}, UserName: "alice", Password: ldapE2EPassword,
	})

	return dir
}

// storedLDAPSteps are the steps on one server.
type storedLDAPSteps struct {
	ldapClient

	ref string
}

// runStoredLDAPOnStore runs the steps of TestLDAPStoredProvider on store.
func runStoredLDAPOnStore(t *testing.T, cli, tofu e2e.Install, store e2e.Store, ip net.IP) {
	t.Helper()

	ctx := t.Context()
	static, first, second := partnerDirectory(t, ip), partnerDirectory(t, ip), partnerDirectory(t, ip)
	unlisted := partnerDirectory(t, ip)

	env := e2e.NewEnvWithLDAPBinary(ctx, t, cli, store, e2e.LDAPDirectories{
		Static: static, Stored: []*ldaptest.Server{first, second},
	})
	checkReady(ctx, t, env)

	b := newBrowser(t, env)
	s := storedLDAPSteps{
		env: env, browser: b.server,
		ref: env.WriteStoredLDAPPassword(t, first.ServicePassword()),
	}

	s.checkRefusals(ctx, t, first, unlisted)
	s.create(ctx, t, first)

	s.signIn(ctx, t, storedLDAPProvider, http.StatusNoContent)
	s.checkCLIs(t, b, tofu)
	s.checkMove(ctx, t, second)
	s.checkEnd(ctx, t)
	s.checkAudit(t, first, second)
}

// admin sends the request req as a fresh administrator and checks the status.
func (s storedLDAPSteps) admin(ctx context.Context, t *testing.T, req e2e.SessionRequest, want int) string {
	t.Helper()

	status, answer := s.env.FreshAdminAPIStatus(ctx, t, req)
	if status != want {
		t.Fatalf("%s %s = %d %s, want %d", req.Method, req.Path, status, answer, want)
	}

	return answer
}

// body returns the create body of the provider at dir, with the URL url and the
// password reference ref.
func (storedLDAPSteps) body(t *testing.T, dir *ldaptest.Server, url, ref string) string {
	t.Helper()

	raw, err := json.Marshal(map[string]any{
		"id": storedLDAPProvider, "mode": "ldap", "displayName": "Partner",
		"ldap": map[string]any{
			"url": url, "bindDn": ldaptest.ServiceDN, "bindPasswordRef": ref, "baseDn": ldaptest.BaseDN,
			"userFilter": "(&(objectClass=person)(uid={user}))", "caBundle": string(dir.CertificatePEM()),
		},
	})
	if err != nil {
		t.Fatalf("encode the provider: %v", err)
	}

	return string(raw)
}

// checkRefusals sends a loopback address, a private address outside the ranges,
// a file outside the list, and the listed file for the directory other, which has
// no entry with it.
func (s storedLDAPSteps) checkRefusals(ctx context.Context, t *testing.T, dir, other *ldaptest.Server) {
	t.Helper()

	for _, tc := range []struct {
		url, ref, want string
		status         int
	}{
		{"ldaps://127.0.0.1", s.ref, "loopback", http.StatusBadRequest},
		{"ldaps://10.255.255.254", s.ref, "--stored-ldap-allowed-ranges", http.StatusBadRequest},
		{dir.LDAPSURL(), "file:/etc/passwd", "--stored-ldap-password-refs", http.StatusConflict},
		{other.LDAPSURL(), s.ref, "--stored-ldap-password-refs", http.StatusConflict},
	} {
		body := s.body(t, dir, tc.url, tc.ref)
		req := e2e.SessionRequest{Method: http.MethodPost, Path: storedLDAPPath, Body: body}

		got := s.admin(ctx, t, req, tc.status)
		if !strings.Contains(got, tc.want) {
			t.Errorf("create at %s with %s = %s, want the text %q", tc.url, tc.ref, got, tc.want)
		}
	}
}

// create makes the provider at dir.
func (s storedLDAPSteps) create(ctx context.Context, t *testing.T, dir *ldaptest.Server) {
	t.Helper()

	got := s.admin(
		ctx,
		t,
		e2e.SessionRequest{Method: http.MethodPost, Path: storedLDAPPath, Body: s.body(t, dir, dir.LDAPSURL(), s.ref)},
		http.StatusCreated,
	)
	if strings.Contains(got, dir.ServicePassword()) {
		t.Fatal("the answer of the create holds the password of the service account")
	}
}

// checkCLIs makes a personal token in the console session of alice, and uses it
// with the Pulumi CLI and the OpenTofu CLI.
func (s storedLDAPSteps) checkCLIs(t *testing.T, b browser, tofu e2e.Install) {
	t.Helper()

	ctx := t.Context()

	expires := serverTime(t, s.env).Add(24 * time.Hour).UTC().Format(time.RFC3339)
	tok := b.ownToken(t, `{"name":"laptop","expiresAt":"`+expires+`"}`)

	s.admin(
		ctx,
		t,
		e2e.SessionRequest{
			Method: http.MethodPost,
			Path:   "/api/server/namespaces/" + e2e.Namespace + "/grants",
			Body:   `{"subject":"principal:` + tok.PrincipalID + `","role":"maintainer"}`,
		},
		http.StatusCreated,
	)

	who, err := s.env.Run(ctx, []string{"PULUMI_ACCESS_TOKEN=" + tok.Secret}, "whoami")
	if err != nil || who.ExitCode != 0 || !strings.Contains(who.Stdout, storedLDAPSubject) {
		t.Fatalf("pulumi whoami = %+v, %v; want %s", who, err, storedLDAPSubject)
	}

	init, err := s.env.RunTofuWithToken(ctx, t, tofu, tok.Secret, "init", "-input=false")
	if err != nil || init.ExitCode != 0 {
		t.Fatalf("tofu init = %+v, %v", init, err)
	}
}

// checkMove refuses another URL in a change, moves the provider to the directory
// next with a rebind, and signs alice in there with the new password of the file.
func (s storedLDAPSteps) checkMove(ctx context.Context, t *testing.T, next *ldaptest.Server) {
	t.Helper()

	one := storedLDAPPath + "/" + storedLDAPProvider

	s.admin(
		ctx,
		t,
		e2e.SessionRequest{
			Method: http.MethodPatch,
			Path:   one,
			Body:   `{"version":1,"ldap":{"url":"` + next.LDAPSURL() + `"}}`,
		},
		http.StatusConflict,
	)

	got := s.admin(
		ctx,
		t,
		e2e.SessionRequest{
			Method: http.MethodPost,
			Path:   one + "/rebind",
			Body:   `{"url":"` + next.LDAPSURL() + `","reason":"the directory moved"}`,
		},
		http.StatusOK,
	)
	if !strings.Contains(got, `"endedSessions":1`) {
		t.Fatalf("rebind = %s, want one ended session", got)
	}

	// The certificate and the password of the first directory do not fit.
	s.signIn(ctx, t, storedLDAPProvider, http.StatusServiceUnavailable)

	raw, err := json.Marshal(map[string]any{
		"version": s.version(ctx, t), "ldap": map[string]any{"caBundle": string(next.CertificatePEM())},
	})
	if err != nil {
		t.Fatalf("encode the change: %v", err)
	}

	s.admin(ctx, t, e2e.SessionRequest{Method: http.MethodPatch, Path: one, Body: string(raw)}, http.StatusOK)
	s.env.WriteStoredLDAPPassword(t, next.ServicePassword())
	s.signIn(ctx, t, storedLDAPProvider, http.StatusNoContent)
}

// version returns the version of the provider.
func (s storedLDAPSteps) version(ctx context.Context, t *testing.T) int64 {
	t.Helper()

	got := s.admin(
		ctx,
		t,
		e2e.SessionRequest{Method: http.MethodGet, Path: storedLDAPPath + "/" + storedLDAPProvider, Body: ""},
		http.StatusOK,
	)

	var doc struct {
		Version int64 `json:"version"`
	}

	if err := json.Unmarshal([]byte(got), &doc); err != nil || doc.Version == 0 {
		t.Fatalf("provider = %s, %v; want a version", got, err)
	}

	return doc.Version
}

// checkEnd disables the provider, which ends the session of alice, and proves that
// a delete is refused while her principal exists.
func (s storedLDAPSteps) checkEnd(ctx context.Context, t *testing.T) {
	t.Helper()

	one := storedLDAPPath + "/" + storedLDAPProvider

	raw, err := json.Marshal(map[string]any{"version": s.version(ctx, t), "enabled": false})
	if err != nil {
		t.Fatalf("encode the change: %v", err)
	}

	s.admin(ctx, t, e2e.SessionRequest{Method: http.MethodPatch, Path: one, Body: string(raw)}, http.StatusOK)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.env.URL+"/api/server/session", http.NoBody)
	if err != nil {
		t.Fatalf("build the session request: %v", err)
	}

	if status, body := s.do(t, req); status != http.StatusUnauthorized {
		t.Fatalf("session after the disable = %d %s, want 401", status, body)
	}

	// A disabled provider gives the answer of a wrong password.
	s.signIn(ctx, t, storedLDAPProvider, http.StatusUnauthorized)

	remove := e2e.SessionRequest{Method: http.MethodDelete, Path: one, Body: ""}

	got := s.admin(ctx, t, remove, http.StatusConflict)
	if !strings.Contains(got, "1 ") {
		t.Errorf("delete = %s, want the number of the principals", got)
	}
}

// checkAudit reads the first page of the installation log, and fails when it holds
// a password.
func (s storedLDAPSteps) checkAudit(t *testing.T, dirs ...*ldaptest.Server) {
	t.Helper()

	page := providerAuditPage(t, s.env, "")
	if !strings.Contains(page, "sign-in-provider:"+storedLDAPProvider) {
		t.Fatal("the audit log holds no change of the stored LDAP provider")
	}

	for _, dir := range dirs {
		if strings.Contains(page, dir.ServicePassword()) || strings.Contains(page, ldapE2EPassword) {
			t.Fatal("the audit log holds a password")
		}
	}
}
