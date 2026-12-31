//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/castest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// casSubject is the subject of the person of the CAS tests: the value of the
// attribute employeeNumber, never the CAS user name.
const casSubject = e2e.CASSignInProvider + ":E1001"

// TestCASSignIn creates a CAS provider through the API and signs a person in
// through a test CAS server, over TLS, on each store. Both CLIs then use a
// personal access token of that person. A used ticket and an answer without the
// subject attribute start no session.
func TestCASSignIn(t *testing.T) {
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

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			if e2e.UseBinaryServer() {
				if _, ok := e2e.PrivateAddress(); !ok {
					t.Skip("this host has no private address for the CAS server: the server binary refuses loopback " +
						"addresses")
				}
			}

			runCASOnStore(t, pulumi, tofu, db)
		})
	}
}

// runCASOnStore runs the steps of TestCASSignIn on one server.
func runCASOnStore(t *testing.T, pulumi, tofu e2e.Install, store e2e.Store) {
	t.Helper()

	env := e2e.NewEnvWithSignIn(t.Context(), t, pulumi, store)
	checkReady(t.Context(), t, env)

	status, raw := env.FreshAdminAPIStatus(t.Context(), t, e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/server/sign-in-providers",
		Body: `{"id":"` + e2e.CASSignInProvider + `","mode":"cas","autoCreate":true,"cas":{"serverURL":"` +
			env.CASIdentityProvider(t).URL() + `","subjectAttribute":"employeeNumber"}}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("create the CAS provider = %d: %s", status, raw)
	}

	b := newBrowser(t, env)
	callback := casCallback(t, b, casPerson("E1001"))
	wantSignedIn(t, b.do(t, b.server, http.MethodGet, callback, nil))

	sess, code := b.session(t)
	if code != http.StatusOK || sess.Subject != casSubject || sess.Provider != e2e.CASSignInProvider {
		t.Fatalf("session = %d %+v, want the subject %s", code, sess, casSubject)
	}

	checkCASRefusals(t, env, callback)
	checkCASToken(t, b, tofu)
}

// checkCASRefusals fails unless a new sign-in with the ticket of the callback
// used, and an answer of the CAS server without the subject attribute, start no
// session. The server refuses the used ticket itself: it does not ask the CAS
// server again.
func checkCASRefusals(t *testing.T, env *e2e.Env, used string) {
	t.Helper()

	b, srv := newBrowser(t, env), env.CASIdentityProvider(t)
	replay := withTicketOf(t, casCallback(t, b, casPerson("E1001")), used)
	before := srv.Validations()
	usedWant := refusalWant{provider: e2e.CASSignInProvider, reason: "sign-in value was used before", kind: "cas"}
	usedBefore := len(usedWant.entries(t, env))

	wantCASRefusal(t, b, "used ticket", replay)

	if got := srv.Validations(); got != before {
		t.Errorf("the server sent the used ticket to the CAS server %d times, want 0", got-before)
	}

	checkOneMoreRefusal(t, env, usedWant, usedBefore)

	answerWant := refusalWant{
		provider: e2e.CASSignInProvider, reason: "identity provider answer failed a check", kind: "cas",
	}
	answerBefore := len(answerWant.entries(t, env))
	wantCASRefusal(t, b, "no subject attribute", casCallback(t, b, casPerson()))
	checkOneMoreRefusal(t, env, answerWant, answerBefore)
}

// withTicketOf returns the callback URL target with the ticket of the callback
// URL used.
func withTicketOf(t *testing.T, target, used string) string {
	t.Helper()

	to, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse the callback: %v", err)
	}

	from, err := url.Parse(used)
	if err != nil {
		t.Fatalf("parse the used callback: %v", err)
	}

	q := to.Query()
	q.Set("ticket", from.Query().Get("ticket"))
	to.RawQuery = q.Encode()

	return to.String()
}

// wantCASRefusal fails unless the callback URL target answers 400 and starts no
// session in the browser b.
func wantCASRefusal(t *testing.T, b browser, name, target string) {
	t.Helper()

	if a := b.do(t, b.server, http.MethodGet, target, nil); a.status != http.StatusBadRequest {
		t.Errorf("%s = %d: %s, want 400", name, a.status, a.body)
	}

	if _, status := b.session(t); status == http.StatusOK {
		t.Errorf("%s started a session", name)
	}
}

// checkCASToken makes a personal access token with the session of b and uses it
// with both CLIs. It then checks that the audit log holds one good sign-in of
// the person.
func checkCASToken(t *testing.T, b browser, tofu e2e.Install) {
	t.Helper()

	ctx := t.Context()
	expires := b.env.Clock(t).Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	tok := b.ownToken(t, `{"name":"cas","expiresAt":"`+expires+`"}`)

	status, body := b.env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
		Body: `{"subject":"principal:` + tok.PrincipalID + `","role":"maintainer"}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("grant maintainer = %d: %s", status, body)
	}

	who, err := b.env.Run(ctx, []string{"PULUMI_ACCESS_TOKEN=" + tok.Secret}, "whoami")
	if err != nil || who.ExitCode != 0 || !strings.Contains(who.Stdout, casSubject) {
		t.Fatalf("pulumi whoami with the token of the CAS session = %+v, %v", who, err)
	}

	init, err := b.env.RunTofuWithToken(ctx, t, tofu, tok.Secret, "init", "-input=false")
	if err != nil || init.ExitCode != 0 {
		t.Fatalf("tofu init with the token of the CAS session = %+v, %v", init, err)
	}

	entries := readAuditEntries(ctx, t, b.env, "@server")
	found := 0

	for i := range entries {
		if entries[i].Action == string(session.ActionSignIn) && entries[i].Outcome == string(audit.OutcomeSuccess) &&
			strings.HasPrefix(entries[i].Object, "principal:"+tok.PrincipalID+"#session:") {
			found++
		}
	}

	if found != 1 {
		t.Errorf("the audit log holds %d entries of the CAS sign-in, want 1", found)
	}
}

// casPerson returns the person alice of the test CAS server with the given
// values of the attribute employeeNumber.
func casPerson(numbers ...string) castest.Person {
	return castest.Person{
		AuthTime: time.Time{}, Attributes: map[string][]string{"employeeNumber": numbers}, User: "alice",
	}
}

// casCallback starts a sign-in in the browser b, signs p in at the test CAS
// server, and returns the callback URL with the ticket. The test server writes
// the ticket in the body of its answer, so the test adds it to the service URL,
// as the redirect of a CAS server does.
func casCallback(t *testing.T, b browser, p castest.Person) string {
	t.Helper()

	srv := b.env.CASIdentityProvider(t)
	srv.SetLogin(p, castest.AnswerSuccess)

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

	return back.String()
}

// wantSignedIn fails unless a is the redirect of a good sign-in.
func wantSignedIn(t *testing.T, a answer) {
	t.Helper()

	if a.status != http.StatusSeeOther || a.location != "/console" {
		t.Fatalf("sign-in = %d to %q, want 303 to /console: %s", a.status, a.location, a.body)
	}
}
