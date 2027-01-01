//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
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
// sign-in. A binary run skips a method by name only when this host has no
// private address for its fixture server.
func TestSignInMatrix(t *testing.T) {
	t.Parallel()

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

	server := newMatrixServer(t, clis, store)
	env := server.env
	checkReady(t.Context(), t, env)
	createMatrixProviders(t, env, server)

	for _, m := range matrixMethods(env) {
		t.Run(m.name, func(t *testing.T) {
			if m.provider == e2e.LDAPTLSProvider && !server.hasLDAP {
				t.Skip(
					"this host has no private address for the LDAP directory: the server binary refuses loopback addresses",
				)
			}

			if m.provider == e2e.CASSignInProvider && !server.hasCAS {
				t.Skip(
					"this host has no private address for the CAS server: the server binary refuses loopback addresses",
				)
			}

			if m.provider == e2e.HeaderSignInProvider && !server.hasHeader {
				t.Skip(
					"this host has no private address for the trusted-header key URL: the server binary refuses " +
						"loopback addresses",
				)
			}

			checkMatrixMethod(t, clis, env, m)
		})
	}
}

// matrixServer has a working server even when this host has no private address
// for the fixtures that the server binary refuses on the loopback.
type matrixServer struct {
	env       *e2e.Env
	hasLDAP   bool
	hasCAS    bool
	hasHeader bool
}

// newMatrixServer starts the server with an LDAP directory where possible.
// The binary only accepts the directory on a private address off the loopback.
func newMatrixServer(t *testing.T, clis matrixCLIs, store e2e.Store) matrixServer {
	t.Helper()

	var dir *ldaptest.Server
	if e2e.UseBinaryServer() {
		ip, ok := e2e.PrivateAddress()
		if !ok {
			return matrixServer{
				env:     e2e.NewEnvWithRealTimeSignIn(t.Context(), t, clis.tofu, store),
				hasLDAP: false, hasCAS: false, hasHeader: false,
			}
		}

		dir = ldaptest.StartOn(t, ip)
	} else {
		dir = ldaptest.Start(t)
	}

	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapE2EUUID}}, UserName: "alice", Password: ldapE2EPassword,
	})

	if e2e.UseBinaryServer() {
		return matrixServer{
			env: e2e.NewEnvWithLDAPBinary(
				t.Context(), t, clis.tofu, store, e2e.LDAPDirectories{Static: dir, Stored: nil},
			),
			hasLDAP: true, hasCAS: true, hasHeader: true,
		}
	}

	return matrixServer{
		env:     e2e.NewEnvWithLDAP(t.Context(), t, clis.tofu, store, dir),
		hasLDAP: true, hasCAS: true, hasHeader: true,
	}
}

// checkMatrixMethod checks one sign-in, its token and its audit entry.
func checkMatrixMethod(t *testing.T, clis matrixCLIs, env *e2e.Env, m matrixMethod) {
	t.Helper()

	ctx := t.Context()
	b := newBrowser(t, env)
	m.signIn(t, b)

	sess, status := b.session(t)
	if status != http.StatusOK || sess.Subject != m.subject || sess.Provider != m.provider {
		t.Fatalf("%s: session = %d %+v, want the subject %s", m.name, status, sess, m.subject)
	}

	tok := b.ownToken(t, `{"name":"matrix"}`)

	status, body := env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
		Body: `{"subject":"principal:` + tok.PrincipalID + `","role":"maintainer"}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("%s: grant maintainer = %d: %s", m.name, status, body)
	}

	checkMatrixCLIs(t, env, clis, m.name, tok)
	checkMatrixEntry(t, env, m.name, tok.PrincipalID)
}

// createMatrixProviders creates the plain OAuth 2.0, the CAS and the trusted
// header provider of the matrix through the API. The CAS and trusted-header
// providers need the fixtures that the server binary can reach on a private
// address of this host.
func createMatrixProviders(t *testing.T, env *e2e.Env, server matrixServer) {
	t.Helper()

	hub := env.PlainIdentityProvider(t)

	providers := map[string]string{
		e2e.PlainSignInProvider: `"mode":"oauth","clientID":"` + e2e.PlainClientID + `","clientSecret":"` +
			e2e.PlainClientSecret + `","authorizationURL":"` + hub.AuthorizationEndpoint() + `","tokenURL":"` +
			hub.TokenEndpoint() + `","userinfoURL":"` + hub.UserinfoEndpoint() + `"`,
	}

	if server.hasCAS {
		providers[e2e.CASSignInProvider] = `"mode":"cas","cas":{"serverURL":"` + env.CASIdentityProvider(t).URL() +
			`","subjectAttribute":"employeeNumber"}`
	}

	if server.hasHeader {
		proxy := env.HeaderIdentityProvider(t)
		providers[e2e.HeaderSignInProvider] = `"mode":"header","header":{"name":"` + proxytest.Header + `","issuer":"` +
			proxytest.Issuer + `","audience":"` + proxytest.Audience + `","keyURL":"` + proxy.KeyURL() +
			`","trustedProxies":["127.0.0.1"]}`
	}

	for id, body := range providers {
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
			name: "cas", provider: e2e.CASSignInProvider, subject: casSubject,
			signIn: func(t *testing.T, b browser) {
				t.Helper()

				wantSignedIn(t, b.do(t, b.server, http.MethodGet, casCallback(t, b, casPerson("E1001")), nil))
			},
		},
		{
			name: "header", provider: e2e.HeaderSignInProvider, subject: e2e.HeaderSignInProvider + ":1001",
			signIn: func(t *testing.T, b browser) {
				t.Helper()

				target := env.URL + "/api/server/sign-in/" + e2e.HeaderSignInProvider + "?return=/console"
				proxy := env.HeaderIdentityProvider(t)

				forged := b.do(t, b.server, http.MethodGet, target,
					http.Header{proxytest.Header: {proxy.ForgedToken(t, "1001")}})
				if forged.status != http.StatusBadRequest {
					t.Fatalf("sign-in with a forged token = %d: %s", forged.status, forged.body)
				}

				if _, status := b.session(t); status == http.StatusOK {
					t.Fatal("a forged token started a session")
				}

				wantSignedIn(t, b.do(t, b.server, http.MethodGet, target,
					http.Header{proxytest.Header: {proxy.Token(t, "1001")}}))
			},
		},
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

	made := p.send(t, http.MethodPost, "/api/dustpan/v1/me/tokens",
		`{"name":"matrix"}`, asBrowser(p.readSession(t, user.Subject)))
	made.want(t, "make a token with the session of the passkey", http.StatusCreated, "")

	var tok e2eToken
	if err := json.Unmarshal([]byte(made.body), &tok); err != nil || tok.Secret == "" {
		t.Fatalf("decode the token of the passkey session: %v", err)
	}

	checkMatrixCLIs(t, env, clis, "passkey", tok)
	checkMatrixEntry(t, env, "passkey", user.PrincipalID)
}

// checkMatrixCLIs runs pulumi up on a new stack and tofu apply on a new
// workspace, both with the name of the method, with the token tok. Then it reads
// the state of both, and it fails unless tok made both of them.
func checkMatrixCLIs(t *testing.T, env *e2e.Env, clis matrixCLIs, method string, tok e2eToken) {
	t.Helper()

	run := func(cli e2e.Install, dir string, extra []string, args ...string) string {
		t.Helper()

		res, err := env.RunAs(t.Context(), cli, dir, extra, args...)
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%s: %s exits %d, %v:\n%s\n%s", method, res.Command, res.ExitCode, err, res.Stdout, res.Stderr)
		}

		return res.Stdout
	}

	dir, pulumiEnv := t.TempDir(), []string{"PULUMI_ACCESS_TOKEN=" + tok.Secret}
	env.WriteFile(t, filepath.Join(dir, "Pulumi.yaml"), scopeProgram)
	run(clis.pulumi, dir, pulumiEnv, "stack", "init", e2e.Namespace+"/scope/matrix-"+method)
	run(clis.pulumi, dir, pulumiEnv, "up", "--yes", "--skip-preview")

	if out := run(clis.pulumi, dir, pulumiEnv, "stack", "export"); !strings.Contains(out, "pulumi:pulumi:Stack") {
		t.Fatalf("%s: the stack has no resource:\n%s", method, out)
	}

	dir, tofuEnv := env.TofuProjectWithToken(t, "matrix-"+method, tok.Secret)
	run(clis.tofu, dir, tofuEnv, "init", "-input=false")
	run(clis.tofu, dir, tofuEnv, "apply", "-input=false", "-auto-approve")

	if out := run(clis.tofu, dir, tofuEnv, "state", "pull"); !strings.Contains(out, `"serial"`) {
		t.Fatalf("%s: the workspace has no state:\n%s", method, out)
	}

	checkMatrixUnits(t, env, method, tok.ID)
}

// checkMatrixUnits fails unless the token tokenID made the stack and the
// workspace of the method. The CLIs have the token of an administrator by
// default, so a good exit code alone does not show which token they used.
func checkMatrixUnits(t *testing.T, env *e2e.Env, method, tokenID string) {
	t.Helper()

	entries, err := fetchAuditEntries(t.Context(), env, e2e.Namespace)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}

	made := map[string]string{}

	for i := range entries {
		if entries[i].Action == string(identity.ActionCollectionCreateUnit) &&
			entries[i].Outcome == string(audit.OutcomeSuccess) {
			made[entries[i].Object] = entries[i].TokenID
		}
	}

	for _, unit := range []string{
		"pulumi:" + e2e.Namespace + "/scope/matrix-" + method, "opentofu:" + e2e.Namespace + "/matrix-" + method,
	} {
		if tokenID == "" || made[unit] != tokenID {
			t.Errorf("%s: the token %q made %s, want %q", method, made[unit], unit, tokenID)
		}
	}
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
