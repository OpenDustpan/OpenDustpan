//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/castest"
	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// matrixCLIs are the CLIs of the sign-in matrix.
type matrixCLIs struct {
	pulumi, tofu e2e.Install
}

// matrixMethod is one sign-in method of the matrix. SignIn signs a person in
// with the browser b.
type matrixMethod struct {
	signIn func(t *testing.T, b browser)
	name   string
	// subject is the subject of the session, and provider its provider.
	subject  string
	provider string
}

// TestSignInMatrix signs a person in with each sign-in method, with no second
// factor, over TLS, on each store. Each session makes a personal access token,
// and both CLIs write state with it. The audit log holds one entry for each
// sign-in.
func TestSignInMatrix(t *testing.T) {
	t.Parallel()

	if e2e.UseBinaryServer() {
		t.Skip("the matrix runs against the in-process server: the binary refuses the test LDAP directory, the test " +
			"CAS server and the test key URL, which are on the loopback")
	}

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	pulumi, err := fetcher.Install(installCtx, e2e.Pulumi(), e2e.Pulumi().Single())
	if err != nil {
		t.Fatalf("install the Pulumi CLI: %v", err)
	}

	tofu, err := fetcher.Install(installCtx, e2e.OpenTofu(), e2e.OpenTofu().Single())
	if err != nil {
		t.Fatalf("install the OpenTofu CLI: %v", err)
	}

	clis := matrixCLIs{pulumi: pulumi, tofu: tofu}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runProviderMatrix(t, clis, db)
			runPasskeyMatrix(t, clis, db)
		})
	}
}

// runProviderMatrix runs the methods that have a sign-in provider on one server.
func runProviderMatrix(t *testing.T, clis matrixCLIs, store e2e.Store) {
	t.Helper()

	ctx := t.Context()

	dir := ldaptest.Start(t)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapE2EUUID}}, UserName: "alice", Password: ldapE2EPassword,
	})

	env := e2e.NewEnvWithLDAP(ctx, t, clis.tofu, store, dir)
	checkReady(ctx, t, env)
	createMatrixProviders(t, env)

	for _, m := range matrixMethods(env) {
		b := newBrowser(t, env)
		m.signIn(t, b)

		sess, status := b.session(t)
		if status != http.StatusOK || sess.Subject != m.subject || sess.Provider != m.provider {
			t.Fatalf("%s: session = %d %+v, want the subject %s", m.name, status, sess, m.subject)
		}

		expires := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
		tok := b.ownToken(t, `{"name":"matrix","expiresAt":"`+expires+`"}`)

		status, body := env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
			Method: http.MethodPost, Path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
			Body: `{"subject":"principal:` + tok.PrincipalID + `","role":"maintainer"}`,
		})
		if status != http.StatusCreated {
			t.Fatalf("%s: grant maintainer = %d: %s", m.name, status, body)
		}

		checkMatrixCLIs(t, env, clis, m.name, tok.Secret)
		checkMatrixEntry(t, env, m.name, tok.PrincipalID)
	}
}

// createMatrixProviders creates the plain OAuth 2.0, the CAS and the trusted
// header provider of the matrix through the API.
func createMatrixProviders(t *testing.T, env *e2e.Env) {
	t.Helper()

	hub, proxy := env.PlainIdentityProvider(t), env.HeaderIdentityProvider(t)

	for id, body := range map[string]string{
		e2e.PlainSignInProvider: `"mode":"oauth","clientID":"` + e2e.PlainClientID + `","clientSecret":"` +
			e2e.PlainClientSecret + `","authorizationURL":"` + hub.AuthorizationEndpoint() + `","tokenURL":"` +
			hub.TokenEndpoint() + `","userinfoURL":"` + hub.UserinfoEndpoint() + `"`,
		e2e.CASSignInProvider: `"mode":"cas","cas":{"serverURL":"` + env.CASIdentityProvider(t).URL() +
			`","subjectAttribute":"employeeNumber"}`,
		e2e.HeaderSignInProvider: `"mode":"header","header":{"name":"` + proxytest.Header + `","issuer":"` +
			proxytest.Issuer + `","audience":"` + proxytest.Audience + `","keyURL":"` + proxy.KeyURL() +
			`","trustedProxies":["127.0.0.1"]}`,
	} {
		status, raw := env.FreshAdminAPIStatus(t.Context(), t, e2e.SessionRequest{
			Method: http.MethodPost, Path: "/api/server/sign-in-providers",
			Body: `{"id":"` + id + `","autoCreate":true,` + body + `}`,
		})
		if status != http.StatusCreated {
			t.Fatalf("create the provider %s = %d: %s", id, status, raw)
		}
	}
}

// matrixMethods returns the methods that have a sign-in provider.
func matrixMethods(env *e2e.Env) []matrixMethod {
	return []matrixMethod{
		{
			name: "oidc", provider: e2e.SignInProvider, subject: e2e.SignInProvider + ":248289761001",
			signIn: func(t *testing.T, b browser) { t.Helper(); b.signIn(t) },
		},
		{
			name: "ldap", provider: e2e.LDAPTLSProvider, subject: e2e.LDAPTLSProvider + ":" + ldapE2EUUID,
			signIn: func(t *testing.T, b browser) {
				t.Helper()

				ldapClient{env: env, browser: b.server}.
					signIn(t.Context(), t, e2e.LDAPTLSProvider, http.StatusNoContent)
			},
		},
		{
			name: "oauth", provider: e2e.PlainSignInProvider, subject: e2e.PlainSignInProvider + ":248289761001",
			signIn: func(t *testing.T, b browser) {
				t.Helper()

				idp := *env.PlainIdentityProvider(t).Client()
				idp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

				wantSignedIn(t, b.signInWith(t, &idp, e2e.PlainSignInProvider))
			},
		},
		{
			name: "cas", provider: e2e.CASSignInProvider, subject: e2e.CASSignInProvider + ":E1001",
			signIn: signInWithCAS,
		},
		{
			name: "header", provider: e2e.HeaderSignInProvider, subject: e2e.HeaderSignInProvider + ":1001",
			signIn: func(t *testing.T, b browser) {
				t.Helper()

				target := env.URL + "/api/server/sign-in/" + e2e.HeaderSignInProvider + "?return=/console"
				proxy := env.HeaderIdentityProvider(t)

				forged := b.do(t, b.server, http.MethodGet, target,
					http.Header{proxytest.Header: {proxy.ForgedToken(t, "1001")}})
				if forged.status != http.StatusUnauthorized {
					t.Fatalf("sign-in with a forged token = %d: %s", forged.status, forged.body)
				}

				wantSignedIn(t, b.do(t, b.server, http.MethodGet, target,
					http.Header{proxytest.Header: {proxy.Token(t, "1001")}}))
			},
		},
	}
}

// signInWithCAS signs the person E1001 in through the test CAS server. The test
// server writes the ticket in the body of its answer, so the test adds it to the
// service URL, as the redirect of a CAS server does.
func signInWithCAS(t *testing.T, b browser) {
	t.Helper()

	srv := b.env.CASIdentityProvider(t)
	srv.SetLogin(castest.Person{
		AuthTime: time.Time{}, Attributes: map[string][]string{"employeeNumber": {"E1001"}}, User: "alice",
	}, castest.AnswerSuccess)

	start := b.do(t, b.server, http.MethodGet,
		b.env.URL+"/api/server/sign-in/"+e2e.CASSignInProvider+"?return=/console", nil)

	login, err := url.Parse(start.location)
	if start.status != http.StatusFound || err != nil {
		t.Fatalf("start of the CAS sign-in = %d to %q, %v: %s", start.status, start.location, err, start.body)
	}

	ticket := b.do(t, srv.Client(), http.MethodGet, start.location, nil)

	back, err := url.Parse(login.Query().Get("service"))
	if ticket.status != http.StatusOK || err != nil {
		t.Fatalf("CAS login = %d, %v: %s", ticket.status, err, ticket.body)
	}

	q := back.Query()
	q.Set("ticket", ticket.body)
	back.RawQuery = q.Encode()

	wantSignedIn(t, b.do(t, b.server, http.MethodGet, back.String(), nil))
}

// wantSignedIn fails unless a is the redirect of a good sign-in.
func wantSignedIn(t *testing.T, a answer) {
	t.Helper()

	if a.status != http.StatusSeeOther || a.location != "/console" {
		t.Fatalf("sign-in = %d to %q, want 303 to /console: %s", a.status, a.location, a.body)
	}
}

// runPasskeyMatrix runs the passkey sign-in on a server of its own, because the
// relying party of a passkey needs a host name in the public URL.
func runPasskeyMatrix(t *testing.T, clis matrixCLIs, store e2e.Store) {
	t.Helper()

	env := e2e.NewEnvWithPasskeys(t.Context(), t, clis.tofu, store)
	user := makePasswordlessUser(t, env)
	auth, cred := env.SeedPasskey(t.Context(), t, user.PrincipalID, "maintainer")
	p := newPasskeySignInClient(t, env, auth, cred)

	p.finish(t, p.finishBody(t, webauthntest.For(p.begin(t)), "")).
		want(t, "sign in with the passkey", http.StatusNoContent, "")

	expires := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	made := p.send(t, http.MethodPost, "/api/dustpan/v1/me/tokens",
		`{"name":"matrix","expiresAt":"`+expires+`"}`, asBrowser(p.readSession(t, user.Subject)))
	made.want(t, "make a token with the session of the passkey", http.StatusCreated, "")

	var tok e2eToken
	if err := json.Unmarshal([]byte(made.body), &tok); err != nil || tok.Secret == "" {
		t.Fatalf("decode the token of the passkey session: %v", err)
	}

	checkMatrixCLIs(t, env, clis, "passkey", tok.Secret)
	checkMatrixEntry(t, env, "passkey", user.PrincipalID)
}

// checkMatrixCLIs runs pulumi up on a new stack and tofu apply on a new
// workspace, both with the name of the method, with token.
func checkMatrixCLIs(t *testing.T, env *e2e.Env, clis matrixCLIs, method, token string) {
	t.Helper()

	run := func(cli e2e.Install, dir string, extra []string, args ...string) {
		t.Helper()

		res, err := env.RunAs(t.Context(), cli, dir, extra, args...)
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%s: %s exits %d, %v:\n%s\n%s", method, res.Command, res.ExitCode, err, res.Stdout, res.Stderr)
		}
	}

	dir, pulumiEnv := t.TempDir(), []string{"PULUMI_ACCESS_TOKEN=" + token}
	env.WriteFile(t, filepath.Join(dir, "Pulumi.yaml"), scopeProgram)
	run(clis.pulumi, dir, pulumiEnv, "stack", "init", e2e.Namespace+"/scope/matrix-"+method)
	run(clis.pulumi, dir, pulumiEnv, "up", "--yes", "--skip-preview")

	dir, tofuEnv := env.TofuProjectWithToken(t, "matrix-"+method, token)
	run(clis.tofu, dir, tofuEnv, "init", "-input=false")
	run(clis.tofu, dir, tofuEnv, "apply", "-input=false", "-auto-approve")
}

// checkMatrixEntry fails unless the audit log holds one entry of a good sign-in
// of the person.
func checkMatrixEntry(t *testing.T, env *e2e.Env, method, principalID string) {
	t.Helper()

	entries, _ := env.ServerRecords(t.Context(), t)
	found := 0

	for i := range entries {
		if entries[i].Action == session.ActionSignIn && entries[i].Outcome == audit.OutcomeSuccess &&
			strings.HasPrefix(entries[i].Object, "principal:"+principalID+"#session:") {
			found++
		}
	}

	if found != 1 {
		t.Fatalf("%s: the audit log holds %d entries of the sign-in, want 1", method, found)
	}
}
