//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/webauthntest"
)

const secondFactorRoute = "/api/dustpan/v1/sign-in/second-factor"

// TestSecondFactorSignIn drives a password sign-in that needs a second factor
// on each store. No CLI signs in this way, so the test plays the browser with
// a cookie jar and a software authenticator. The session makes an access
// token, and both CLIs use that token for one operation.
func TestSecondFactorSignIn(t *testing.T) {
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
		t.Fatalf("install %s: %v", e2e.Pulumi().Name, err)
	}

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

			runSecondFactorOnStore(t, e2e.NewEnvWithPasskeys(t.Context(), t, tofu, db), tofu, pulumi)
		})
	}
}

// runSecondFactorOnStore runs the steps on the server of env.
func runSecondFactorOnStore(t *testing.T, env *e2e.Env, tofu, pulumi e2e.Install) {
	t.Helper()

	user := makePasswordlessUser(t, env)
	setPassword(t, env, user.SetUpCode)

	const password = `{"userName":"pat","password":"` + e2ePassword + `"}`

	localClient{env: env, browser: env.BrowserClient(t)}.
		send(t, http.MethodPost, "/api/dustpan/v1/sign-in/password", password, asBrowser("")).
		want(t, "password while MFA is off", http.StatusNoContent, "")

	turnMFAOn(t, env)

	// The installation has no SSO provider and no value for the password
	// sign-in, so a person with no factor still signs in.
	localClient{env: env, browser: env.BrowserClient(t)}.
		send(t, http.MethodPost, "/api/dustpan/v1/sign-in/password", password, asBrowser("")).
		want(t, "password of a person with no factor while MFA is on", http.StatusNoContent, "")

	refuseMFALockout(t, env)

	auth, cred := env.SeedPasskey(t.Context(), t, user.PrincipalID, "maintainer")
	p := newPasskeySignInClient(t, env, auth, cred)

	p.send(t, http.MethodPost, "/api/dustpan/v1/sign-in/password", password, asBrowser("")).
		want(t, "password of a person with a factor", http.StatusAccepted, "")
	p.send(t, http.MethodGet, "/api/server/session", "", asBrowser("")).
		want(t, "session after the password alone", http.StatusUnauthorized, "auth.unauthenticated")
	p.send(t, http.MethodPost, secondFactorRoute, `{"method":"totp","code":"000000"}`, asBrowser("")).
		want(t, "a factor that the person does not have", http.StatusUnauthorized, "mfa.second-factor-failed")

	options := p.send(t, http.MethodPost, secondFactorRoute+"/passkey-options", "", asBrowser(""))
	options.want(t, "start the passkey ceremony", http.StatusOK, "")

	challenge, err := webauthntest.ChallengeOf([]byte(options.body))
	if err != nil {
		t.Fatalf("challenge of %s: %v", options.body, err)
	}

	response, err := p.auth.Assert(p.cred, webauthntest.For(challenge))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	body := `{"method":"passkey","response":` + string(response) + `}`
	p.send(t, http.MethodPost, secondFactorRoute, body, asBrowser("")).
		want(t, "the passkey", http.StatusNoContent, "")
	p.send(t, http.MethodPost, secondFactorRoute, body, asBrowser("")).
		want(t, "the same passkey response again", http.StatusUnauthorized, "mfa.second-factor-failed")

	useSessionToken(t, p, user.Subject, tofu, pulumi)
}

// setPassword gives the local user the password e2ePassword.
func setPassword(t *testing.T, env *e2e.Env, setUpCode string) {
	t.Helper()

	localClient{env: env, browser: env.BrowserClient(t)}.
		send(t, http.MethodPost, "/api/dustpan/v1/local-users/redeem",
			`{"oneTimeCode":"`+setUpCode+`","password":"`+e2ePassword+`"}`, asBrowser("")).
		want(t, "set the password", http.StatusNoContent, "")
}

// turnMFAOn sets mfa.enabled through the settings API.
func turnMFAOn(t *testing.T, env *e2e.Env) {
	t.Helper()

	if resp := patchSettings(t, env, `{"mfa.enabled":true}`); resp.Status != http.StatusOK {
		t.Fatalf("turn MFA on = %d: %s", resp.Status, resp.Body)
	}
}

// refuseMFALockout sets the password sign-in to on while MFA is on. The server
// refuses it: a person with no factor could not sign in next to an SSO provider.
func refuseMFALockout(t *testing.T, env *e2e.Env) {
	t.Helper()

	resp := patchSettings(t, env, `{"signIn.localPassword.enabled":"true"}`)
	if resp.Status != http.StatusBadRequest || !strings.Contains(string(resp.Body), "mfa.enabled") {
		t.Fatalf("password sign-in on next to MFA = %d: %s, want 400 with the reason", resp.Status, resp.Body)
	}
}

// patchSettings changes the settings of the installation with patch.
func patchSettings(t *testing.T, env *e2e.Env, patch string) e2e.APIResponse {
	t.Helper()

	read, _ := settingsRead(t.Context(), t, env, settingsRoute)

	resp, err := env.ServerAPIStatusKeyed(t.Context(), e2e.TypedRequest{
		Token: env.AdminToken(), Method: http.MethodPatch, Path: settingsRoute,
		ContentType: "application/merge-patch+json", Body: patch, IfMatch: read.Header.Get("ETag"),
	}, e2e.NewIdempotencyKey())
	if err != nil {
		t.Fatalf("change the settings: %v", err)
	}

	return resp
}

// serverTime returns the time that the server gives in its answer.
func serverTime(t *testing.T, env *e2e.Env) time.Time {
	t.Helper()

	read, _ := settingsRead(t.Context(), t, env, settingsRoute)

	at, err := http.ParseTime(read.Header.Get("Date"))
	if err != nil {
		t.Fatalf("the Date of the answer: %v", err)
	}

	return at
}

// useSessionToken makes an access token in the session of p and uses it with
// both CLIs.
func useSessionToken(t *testing.T, p passkeySignInClient, subject string, tofu, pulumi e2e.Install) {
	t.Helper()

	expires := serverTime(t, p.env).Add(24 * time.Hour).UTC().Format(time.RFC3339)
	token := p.send(t, http.MethodPost, "/api/dustpan/v1/me/tokens",
		`{"name":"laptop","expiresAt":"`+expires+`"}`, asBrowser(p.readSession(t, subject)))
	token.want(t, "make a token with the session", http.StatusCreated, "")

	var tok e2eToken
	if err := json.Unmarshal([]byte(token.body), &tok); err != nil || tok.Secret == "" {
		t.Fatalf("the answer has no token (%v)", err)
	}

	whoami, err := p.env.RunAs(
		t.Context(), pulumi, t.TempDir(), []string{"PULUMI_ACCESS_TOKEN=" + tok.Secret}, "whoami",
	)
	if err != nil || whoami.ExitCode != 0 || !strings.Contains(whoami.Stdout, subject) {
		t.Fatalf("pulumi whoami with the token = exit %d, %v; want the subject %s", whoami.ExitCode, err, subject)
	}

	initRun, err := p.env.RunTofuWithToken(t.Context(), t, tofu, tok.Secret, "init", "-input=false")
	if err != nil || initRun.ExitCode != 0 {
		t.Fatalf("tofu init with the token = exit %d, %v", initRun.ExitCode, err)
	}
}
