//go:build e2e

package e2e_test

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/totp"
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

	// The policy now needs a factor of each person. The session of alice stays,
	// but her password alone is no fresh step any more, so she needs a code.
	requireFactors(t, env)

	alice.csrf = addTOTPWithCode(t, admin, c, alice)
	alice.csrf = removeTOTP(t, c, alice)

	addPasskeyWithCode(t, env, admin, c, alice)
}

// addPasskeyWithCode adds the first passkey of a person who has no factor any
// more. The session has no fresh step, so the finish needs an enrollment code.
func addPasskeyWithCode(t *testing.T, env *e2e.Env, admin codeIssuer, c localClient, person signedInPerson) {
	t.Helper()

	const register = "/api/dustpan/v1/me/passkeys/register/"

	auth := webauthntest.New("localhost", env.PasskeyOrigin(t))

	cred, err := webauthntest.NewCredential([]byte(person.principal), false)
	if err != nil {
		t.Fatalf("make the credential: %v", err)
	}

	finish := func(code string) localAnswer {
		begin := c.send(t, http.MethodPost, register+"begin", "", asBrowser(person.csrf))
		begin.want(t, "begin with no fresh step", http.StatusOK, "")

		challenge, err := webauthntest.ChallengeOf([]byte(begin.body))
		if err != nil {
			t.Fatalf("challenge: %v", err)
		}

		response, err := auth.Register(cred, webauthntest.For(challenge))
		if err != nil {
			t.Fatalf("register: %v", err)
		}

		body, err := json.Marshal(map[string]any{
			"name": "first-key", "enrollmentCode": code, "response": json.RawMessage(response),
		})
		if err != nil {
			t.Fatalf("encode the finish body: %v", err)
		}

		return c.send(t, http.MethodPost, register+"finish", string(body), asBrowser(person.csrf))
	}

	finish("").want(t, "finish with no code", http.StatusForbidden, "mfa.fresh-step-required")
	finish(admin.issue(t).Code).want(t, "finish with a code", http.StatusCreated, "")

	p := passkeySignInClient{localClient: c, auth: auth, cred: cred}
	p.finish(t, p.finishBody(t, webauthntest.For(p.begin(t)), "")).
		want(t, "sign in with the first passkey", http.StatusNoContent, "")
}

// removeTOTP lists the factors of the person and removes the TOTP factor. The
// session keeps no fresh step, so it cannot remove a second one. It returns
// the CSRF value of the new session cookie.
func removeTOTP(t *testing.T, c localClient, person signedInPerson) string {
	t.Helper()

	const factors = "/api/dustpan/v1/me/factors"

	list := c.send(t, http.MethodGet, factors, "", asBrowser(person.csrf))
	list.want(t, "list the factors", http.StatusOK, "")

	var doc struct {
		Factors []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"factors"`
	}

	if err := json.Unmarshal([]byte(list.body), &doc); err != nil || len(doc.Factors) != 1 ||
		doc.Factors[0].Kind != "totp" {
		t.Fatalf("factors = %s (%v), want one TOTP factor", list.body, err)
	}

	target := factors + "/totp/" + doc.Factors[0].ID

	c.send(t, http.MethodDelete, target, "", asAdmin()).
		want(t, "remove with a token", http.StatusForbidden, "mfa.fresh-step-required")
	c.send(t, http.MethodDelete, target, "", asBrowser(person.csrf)).
		want(t, "remove", http.StatusNoContent, "")

	csrf := c.readSession(t, person.subject)
	c.send(t, http.MethodDelete, target, "", asBrowser(csrf)).
		want(t, "remove from the new session", http.StatusForbidden, "mfa.fresh-step-required")

	empty := c.send(t, http.MethodGet, factors, "", asBrowser(csrf))
	empty.want(t, "list after the remove", http.StatusOK, "")

	if !strings.Contains(empty.body, `"factors":[]`) {
		t.Fatalf("factors = %s, want none", empty.body)
	}

	return csrf
}

// requireFactors turns MFA on for each person.
func requireFactors(t *testing.T, env *e2e.Env) {
	t.Helper()

	read, _ := settingsRead(t.Context(), t, env, settingsRoute)

	resp, err := env.ServerAPIStatusKeyed(t.Context(), e2e.TypedRequest{
		Token: env.AdminToken(), Method: http.MethodPatch, Path: settingsRoute,
		ContentType: "application/merge-patch+json", Body: `{"mfa.enabled":true,"mfa.requireForAll":true}`,
		IfMatch: read.Header.Get("ETag"),
	}, e2e.NewIdempotencyKey())
	if err != nil || resp.Status != http.StatusOK {
		t.Fatalf("require a factor = %d, %v: %s", resp.Status, err, resp.Body)
	}
}

// addTOTPWithCode adds the TOTP factor of the person with an enrollment code,
// and then signs the person in with the password and the factor. It returns
// the CSRF value of the new session, which has a fresh step.
func addTOTPWithCode(t *testing.T, admin codeIssuer, c localClient, person signedInPerson) string {
	t.Helper()

	const enroll = "/api/dustpan/v1/me/factors/totp/enroll"

	c.send(t, http.MethodPost, enroll, `{}`, asBrowser(person.csrf)).
		want(t, "enroll with no proof", http.StatusForbidden, "mfa.fresh-step-required")

	code := `{"enrollmentCode":"` + admin.issue(t).Code + `"}`
	added := c.send(t, http.MethodPost, enroll, code, asBrowser(person.csrf))
	added.want(t, "enroll with a code", http.StatusCreated, "")
	c.send(t, http.MethodPost, enroll, code, asBrowser(person.csrf)).
		want(t, "the same code again", http.StatusForbidden, "mfa.second-factor-failed")

	var factor struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}

	if err := json.Unmarshal([]byte(added.body), &factor); err != nil || factor.ID == "" {
		t.Fatalf("the answer has no factor (%v)", err)
	}

	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(factor.Secret)
	if err != nil {
		t.Fatalf("decode the secret of the factor: %v", err)
	}

	step := totp.StepOf(time.Now())
	c.send(t, http.MethodPost, "/api/dustpan/v1/me/factors/totp/"+factor.ID+"/confirm",
		`{"code":"`+totp.Code(secret, step)+`"}`, asBrowser(person.csrf)).
		want(t, "confirm", http.StatusNoContent, "")

	signIn := func(name string, step int64, status int, code string) {
		c.send(t, http.MethodPost, "/api/dustpan/v1/sign-in/password",
			`{"userName":"alice","password":"`+e2ePassword+`"}`, asBrowser("")).
			want(t, "password of a person with a factor", http.StatusAccepted, "")
		c.send(t, http.MethodPost, secondFactorRoute,
			`{"method":"totp","code":"`+totp.Code(secret, step)+`"}`, asBrowser("")).
			want(t, name, status, code)
	}

	// The confirm used its step, so the sign-in takes the next one.
	signIn("the code of the confirm again", step, http.StatusUnauthorized, "mfa.second-factor-failed")
	signIn("the next code", step+1, http.StatusNoContent, "")

	return c.readSession(t, person.subject)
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
