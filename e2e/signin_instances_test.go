//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestSignInAcrossInstances proves the console sign-in, session, access token
// and audit entry across two server binaries of one installation on one
// PostgreSQL database. The start of the sign-in reaches instance 0, the
// callback reaches instance 1, the session and the token work on both, and a
// tampered state or session cookie fails closed. It needs E2E_INSTANCES above
// 1 (make e2e-ha).
func TestSignInAcrossInstances(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the binary trust of the test provider through SSL_CERT_FILE needs Linux, not %s", runtime.GOOS)
	}

	instances, err := e2e.Instances()
	if err != nil {
		t.Fatalf("instances: %v", err)
	}

	if instances < 2 {
		t.Skip("needs E2E_INSTANCES above 1: run make e2e-ha")
	}

	if e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), e2e.StorePostgres)
	checkReady(ctx, t, env)

	cluster := env.HA(t)
	if cluster.Size() < 2 {
		t.Fatalf("cluster size = %d, want at least 2", cluster.Size())
	}

	idpClient := noRedirectClient(env.IdentityProvider(t).Client())
	callback, stateCookie := startInstanceSignIn(ctx, t, cluster, idpClient)
	sessionCookie := finishInstanceSignIn(ctx, t, cluster, callback, stateCookie)

	csrf := checkSessionsOnInstances(ctx, t, cluster, sessionCookie)
	tok := makeInstanceToken(ctx, t, cluster, sessionCookie, csrf)
	checkTokenOnInstanceZero(ctx, t, cluster, tok)
	checkInstanceAudit(ctx, t, cluster, env, tok.PrincipalID)
	checkTamperedStateFailsClosed(ctx, t, cluster, idpClient)
}

// noRedirectClient returns a copy of client that follows no redirect.
func noRedirectClient(client *http.Client) *http.Client {
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &c
}

// startInstanceSignIn starts an OIDC sign-in on instance 0 and follows the
// test provider. It returns the callback URL and the sealed state cookie.
func startInstanceSignIn(
	ctx context.Context, t *testing.T, cluster *e2e.HACluster, idpClient *http.Client,
) (*url.URL, string) {
	t.Helper()

	start, err := cluster.Send(ctx, 0, e2e.InstanceRequest{
		Method: http.MethodGet, Path: "/api/server/sign-in/" + e2e.SignInProvider + "?return=/console",
		Header: nil, Body: "",
	})
	if err != nil || start.Status != http.StatusFound || start.Header.Get("Location") == "" {
		t.Fatalf("start of the sign-in on instance 0 = %+v, %v; want 302", start, err)
	}

	stateCookie := cookieHeaderOf(start.Header)
	if stateCookie == "" {
		t.Fatal("the start of the sign-in set no state cookie")
	}

	authReq, err := http.NewRequestWithContext(ctx, http.MethodGet, start.Header.Get("Location"), http.NoBody)
	if err != nil {
		t.Fatalf("build the authorization request: %v", err)
	}

	authResp, err := idpClient.Do(authReq)
	if err != nil {
		t.Fatalf("authorization at the test provider: %v", err)
	}

	if authResp.Body != nil {
		if closeErr := authResp.Body.Close(); closeErr != nil {
			t.Fatalf("close the authorization answer: %v", closeErr)
		}
	}

	if authResp.StatusCode != http.StatusFound {
		t.Fatalf("authorization at the test provider = %d, want 302", authResp.StatusCode)
	}

	callback, err := url.Parse(authResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse the callback URL: %v", err)
	}

	return callback, stateCookie
}

// finishInstanceSignIn sends the callback to instance 1 with the state cookie
// that instance 0 sealed. It returns the session cookie.
func finishInstanceSignIn(
	ctx context.Context, t *testing.T, cluster *e2e.HACluster, callback *url.URL, stateCookie string,
) string {
	t.Helper()

	back, err := cluster.Send(ctx, 1, e2e.InstanceRequest{
		Method: http.MethodGet, Path: callback.RequestURI(),
		Header: http.Header{"Cookie": {stateCookie}}, Body: "",
	})
	if err != nil || back.Status != http.StatusSeeOther || back.Header.Get("Location") != "/console" {
		t.Fatalf("callback on instance 1 = %+v, %v; want 303 to /console", back, err)
	}

	sessionCookie := cookieHeaderOf(back.Header, "__Host-dustpan_session")
	if sessionCookie == "" {
		t.Fatalf("the callback on instance 1 set no session cookie: %v", back.Header.Values("Set-Cookie"))
	}

	return sessionCookie
}

// checkSessionsOnInstances reads the session on each instance, checks that a
// tampered cookie fails closed, and returns the CSRF token.
func checkSessionsOnInstances(ctx context.Context, t *testing.T, cluster *e2e.HACluster, sessionCookie string) string {
	t.Helper()

	csrf := ""

	for i := range cluster.Size() {
		sess := readInstanceSession(ctx, t, cluster, i, sessionCookie)
		csrf = sess.CSRFToken
	}

	refused, err := cluster.Send(ctx, 1, e2e.InstanceRequest{
		Method: http.MethodGet, Path: "/api/server/session",
		Header: http.Header{"Cookie": {tamperCookie(t, sessionCookie)}}, Body: "",
	})
	if err != nil || refused.Status != http.StatusUnauthorized {
		t.Fatalf("session on instance 1 with a tampered cookie = %+v, %v; want 401", refused, err)
	}

	return csrf
}

// readInstanceSession reads the session of the cookie on instance i.
func readInstanceSession(ctx context.Context, t *testing.T, cluster *e2e.HACluster, i int, cookie string) e2eSession {
	t.Helper()

	resp, err := cluster.Send(ctx, i, e2e.InstanceRequest{
		Method: http.MethodGet, Path: "/api/server/session",
		Header: http.Header{"Cookie": {cookie}}, Body: "",
	})
	if err != nil || resp.Status != http.StatusOK {
		t.Fatalf("session on instance %d = %+v, %v; want 200", i, resp, err)
	}

	var sess e2eSession
	if decodeErr := json.Unmarshal([]byte(resp.Body), &sess); decodeErr != nil ||
		sess.Subject != e2e.SignInProvider+":248289761001" || sess.CSRFToken == "" {
		t.Fatalf("session on instance %d = %+v, %v; want the subject with a CSRF token", i, sess, decodeErr)
	}

	return sess
}

// makeInstanceToken makes a personal access token on instance 1 with the
// session cookie and the CSRF token.
func makeInstanceToken(
	ctx context.Context, t *testing.T, cluster *e2e.HACluster, sessionCookie, csrf string,
) e2eToken {
	t.Helper()

	made, err := cluster.Send(ctx, 1, e2e.InstanceRequest{
		Method: http.MethodPost, Path: "/api/dustpan/v1/me/tokens", Body: `{"name":"instances"}`,
		Header: http.Header{
			"Cookie": {sessionCookie}, "X-Dustpan-Csrf": {csrf},
			"Content-Type": {"application/json"}, "Sec-Fetch-Site": {"same-origin"},
		},
	})
	if err != nil || made.Status != http.StatusCreated {
		t.Fatalf("make a token on instance 1 = %+v, %v; want 201", made, err)
	}

	var tok e2eToken
	if decodeErr := json.Unmarshal([]byte(made.Body), &tok); decodeErr != nil ||
		tok.Secret == "" || tok.PrincipalID == "" {
		t.Fatalf("decode the token of instance 1: %v: %s", decodeErr, made.Body)
	}

	return tok
}

// checkTokenOnInstanceZero uses the token on instance 0, and checks that a
// wrong token fails there.
func checkTokenOnInstanceZero(ctx context.Context, t *testing.T, cluster *e2e.HACluster, tok e2eToken) {
	t.Helper()

	who, err := cluster.Send(ctx, 0, e2e.InstanceRequest{
		Method: http.MethodGet, Path: "/api/user",
		Header: http.Header{"Authorization": {"token " + tok.Secret}}, Body: "",
	})
	if err != nil || who.Status != http.StatusOK ||
		!strings.Contains(who.Body, `"githubLogin":"`+e2e.SignInProvider+`:248289761001"`) {
		t.Fatalf("use the token on instance 0 = %+v, %v; want 200 with the subject", who, err)
	}

	bad, err := cluster.Send(ctx, 0, e2e.InstanceRequest{
		Method: http.MethodGet, Path: "/api/user",
		Header: http.Header{"Authorization": {"token not-a-token"}}, Body: "",
	})
	if err != nil || bad.Status != http.StatusUnauthorized {
		t.Fatalf("wrong token on instance 0 = %+v, %v; want 401", bad, err)
	}
}

// checkInstanceAudit proves that the success entry of the sign-in is in the
// audit log of both instances.
func checkInstanceAudit(
	ctx context.Context, t *testing.T, cluster *e2e.HACluster, env *e2e.Env, principalID string,
) {
	t.Helper()

	for i := range cluster.Size() {
		auditResp, err := cluster.Send(ctx, i, e2e.InstanceRequest{
			Method: http.MethodGet, Path: "/api/audit/entries?organization=@server&pageSize=200",
			Header: http.Header{"Authorization": {"token " + env.AdminToken()}}, Body: "",
		})
		if err != nil || auditResp.Status != http.StatusOK {
			t.Fatalf("audit list on instance %d = %+v, %v; want 200", i, auditResp, err)
		}

		if found := countSignInAudit(t, auditResp.Body, principalID); found != 1 {
			t.Fatalf("audit entries of the sign-in on instance %d = %d, want 1", i, found)
		}
	}
}

// countSignInAudit returns the number of success sign-in entries of the
// principal principalID in the audit list body.
func countSignInAudit(t *testing.T, body, principalID string) int {
	t.Helper()

	var page struct {
		Entries []auditListItem `json:"entries"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("decode the audit list: %v", err)
	}

	found := 0

	for i := range page.Entries {
		if page.Entries[i].Action == string(session.ActionSignIn) &&
			page.Entries[i].Outcome == string(audit.OutcomeSuccess) &&
			strings.HasPrefix(page.Entries[i].Object, "principal:"+principalID+"#session:") {
			found++
		}
	}

	return found
}

// checkTamperedStateFailsClosed starts a sign-in on instance 0, tampers with
// its state cookie, and checks that the callback fails closed on instance 1.
func checkTamperedStateFailsClosed(
	ctx context.Context, t *testing.T, cluster *e2e.HACluster, idpClient *http.Client,
) {
	t.Helper()

	callback, stateCookie := startInstanceSignIn(ctx, t, cluster, idpClient)
	refused, err := cluster.Send(ctx, 1, e2e.InstanceRequest{
		Method: http.MethodGet, Path: callback.RequestURI(),
		Header: http.Header{"Cookie": {tamperCookie(t, stateCookie)}}, Body: "",
	})
	if err != nil || refused.Status != http.StatusBadRequest {
		t.Fatalf("callback with a tampered state cookie on instance 1 = %+v, %v; want 400", refused, err)
	}
}

// cookieHeaderOf returns the name=value pairs of the cookies that header sets.
// With name, it keeps that cookie only.
func cookieHeaderOf(header http.Header, name ...string) string {
	var pairs []string

	for _, line := range header.Values("Set-Cookie") {
		pair, _, _ := strings.Cut(line, ";")
		key, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || value == "" {
			continue
		}

		if len(name) == 1 && key != name[0] {
			continue
		}

		pairs = append(pairs, key+"="+value)
	}

	return strings.Join(pairs, "; ")
}

// tamperCookie changes one character of the last value in the Cookie header.
func tamperCookie(t *testing.T, cookie string) string {
	t.Helper()

	key, value, ok := strings.Cut(cookie, "=")
	if !ok || value == "" {
		t.Fatalf("cookie %q has no value", cookie)
	}

	last := value[len(value)-1]
	replacement := byte('A')
	if last == replacement {
		replacement = 'B'
	}

	return key + "=" + value[:len(value)-1] + string(replacement)
}
