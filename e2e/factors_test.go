//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/webauthntest"
)

// TestFirstFactorWithCode drives the routes that give a person the first
// second factor, on each store. No CLI enrolls a factor, so the test plays the
// browser of the person and the browser of an administrator. The administrator
// signs in with a passkey, which is a fresh step.
func TestFirstFactorWithCode(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	tofu, err := fetcher.Install(installCtx, e2e.OpenTofu(), e2e.OpenTofu().Single())
	if err != nil {
		t.Fatalf("install %s: %v", e2e.OpenTofu().Name, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runFirstFactorOnStore(t, e2e.NewEnvWithPasskeys(t.Context(), t, tofu, db))
		})
	}
}

// codeIssuer is the browser of an administrator with a fresh step, who issues
// enrollment codes for the person of the path.
type codeIssuer struct {
	localClient

	csrf string
	path string
}

// issuedCode is the answer to the issue of a code.
type issuedCode struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// newCodeIssuer makes the site administrator pat, signs pat in with a passkey
// and returns the browser.
func newCodeIssuer(t *testing.T, env *e2e.Env, person string) codeIssuer {
	t.Helper()

	user := makePasswordlessUser(t, env)
	auth, cred := env.SeedPasskey(t.Context(), t, user.PrincipalID, "")

	status, answer, err := env.ServerAPIStatus(t.Context(), http.MethodPost, "/api/server/grants",
		`{"subject":"principal:`+user.PrincipalID+`","role":"site-administrator"}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("grant the role = %d, %v: %s", status, err, answer)
	}

	p := newPasskeySignInClient(t, env, auth, cred)
	p.finish(t, p.finishBody(t, webauthntest.For(p.begin(t)), "")).
		want(t, "sign in as the administrator", http.StatusNoContent, "")

	return codeIssuer{
		localClient: p.localClient, csrf: p.readSession(t, user.Subject),
		path: "/api/dustpan/v1/principals/" + person + "/enrollment-codes",
	}
}

// issue makes a new code for the person.
func (i codeIssuer) issue(t *testing.T) issuedCode {
	t.Helper()

	a := i.send(t, http.MethodPost, i.path, `{"reason":"first factor"}`, asBrowser(i.csrf))
	a.want(t, "issue a code", http.StatusCreated, "")

	var code issuedCode
	if err := json.Unmarshal([]byte(a.body), &code); err != nil || code.ID == "" || code.Code == "" {
		t.Fatalf("the answer has no code (%v)", err)
	}

	return code
}

// runFirstFactorOnStore runs the steps on the server of env.
func runFirstFactorOnStore(t *testing.T, env *e2e.Env) {
	t.Helper()

	c := localClient{env: env, browser: env.BrowserClient(t)}
	alice := signInAlice(t, c)
	admin := newCodeIssuer(t, env, alice.principal)

	checkEnrollmentCodes(t, admin, c, alice)
}

// checkEnrollmentCodes issues, shows and revokes a code. A token has no fresh
// step, and the person has no right to issue a code.
func checkEnrollmentCodes(t *testing.T, admin codeIssuer, c localClient, person signedInPerson) {
	t.Helper()

	const reason = `{"reason":"first factor"}`

	admin.send(t, http.MethodPost, admin.path, reason, asAdmin()).
		want(t, "issue with a token", http.StatusForbidden, "mfa.fresh-step-required")

	own := c.send(t, http.MethodPost, admin.path, reason, asBrowser(person.csrf))
	if own.status != http.StatusForbidden && own.status != http.StatusNotFound {
		t.Fatalf("issue for oneself = %d, want a refusal", own.status)
	}

	code := admin.issue(t)

	shown := admin.send(t, http.MethodGet, admin.path, "", asBrowser(admin.csrf))
	shown.want(t, "show the open code", http.StatusOK, "")

	if !strings.Contains(shown.body, code.ID) || strings.Contains(shown.body, code.Code) {
		t.Fatal("the open code has no ID, or the answer shows its text")
	}

	admin.send(t, http.MethodDelete, admin.path+"/"+code.ID, "", asBrowser(admin.csrf)).
		want(t, "revoke the code", http.StatusNoContent, "")
	admin.send(t, http.MethodGet, admin.path, "", asBrowser(admin.csrf)).
		want(t, "show after the revoke", http.StatusNotFound, "mfa.enrollment-code-not-found")
}
