package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/session"
)

// hostileSiteRow is one request that a page of another site can send, or that
// carries a header of another site.
type hostileSiteRow struct {
	name    string
	headers map[string]string
}

// hostileBodyRows returns the requests of another site for a sign-in route that
// reads a body. Each one fails the check of the media type or of the origin.
func hostileBodyRows() []hostileSiteRow {
	const evil = "https://evil.example"

	return []hostileSiteRow{
		{"a text/plain request of another site", map[string]string{
			"Content-Type": "text/plain", "Origin": evil, "Sec-Fetch-Site": "cross-site",
		}},
		{"a URL-encoded form", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}},
		{"a multipart form", map[string]string{"Content-Type": "multipart/form-data; boundary=x"}},
		{"no media type", map[string]string{}},
		{"JSON from a foreign origin", map[string]string{"Content-Type": "application/json", "Origin": evil}},
		{"JSON from the null origin", map[string]string{"Content-Type": "application/json", "Origin": "null"}},
		{"JSON marked cross-site", map[string]string{
			"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site",
		}},
	}
}

// hostileOriginRows returns the requests of another site for a sign-in route
// that takes no body. Each one fails the check of the origin.
func hostileOriginRows() []hostileSiteRow {
	const evil = "https://evil.example"

	return []hostileSiteRow{
		{"a text/plain request of another site", map[string]string{
			"Content-Type": "text/plain", "Origin": evil, "Sec-Fetch-Site": "cross-site",
		}},
		{"a foreign origin", map[string]string{"Origin": evil}},
		{"the null origin", map[string]string{"Origin": "null"}},
		{"marked cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}},
	}
}

// otherSiteEntriesOf counts the denied sign-in entries of another site with
// the subject actor in the installation scope of st.
func otherSiteEntriesOf(t *testing.T, st *sqlite.Store, actor string) int {
	t.Helper()

	n := 0

	entries := serverEntries(t, st)
	for i := range entries {
		e := &entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == session.ActionSignIn && e.Subject == actor &&
			strings.Contains(e.Reason, "another site") {
			n++
		}
	}

	return n
}

// sendWith sends a POST to target with body and headers to handler.
func sendWith(t *testing.T, handler http.Handler, target, body string, headers map[string]string,
) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	return rec
}

// TestDevCodeRefusesAnotherSite proves the check against login CSRF at the dev
// sign-in: a request of another site with the right code gets 403, no cookie,
// spends no unit of the failure budget and does not spend the code, and
// writes one denied audit entry.
func TestDevCodeRefusesAnotherSite(t *testing.T) {
	t.Parallel()

	for _, row := range hostileBodyRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			checkDevCodeOtherSite(t, row)
		})
	}
}

// checkDevCodeOtherSite sends the right code with the headers of row to a new
// dev sign-in and checks the refusal.
func checkDevCodeOtherSite(t *testing.T, row hostileSiteRow) {
	t.Helper()

	env := newDevEnv(t, devEnvOptions{
		authz: nil, kind: installation.KindDev, noCode: false, noAccess: false, noAdmin: false,
		grantFails: false,
	})

	rec := sendWith(t, env.handler, devCodeRoute, codeBody(env.code), row.headers)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d %s, want 403", rec.Code, rec.Body)
	}

	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("the refusal set a cookie")
	}

	if got := env.limiter.count(); got != 0 {
		t.Fatalf("failure budget spent %d times, want 0", got)
	}

	if got := otherSiteEntriesOf(t, env.store, "sign-in:dev"); got != 1 {
		t.Fatalf("denied sign-in entries = %d, want 1", got)
	}

	// The refusal never spends the code.
	if again := env.post(t, codeBody(env.code)); again.Code != http.StatusNoContent {
		t.Fatalf("right code after the refusal: status = %d, want 204", again.Code)
	}
}

// TestPasskeySignInRefusesAnotherSite proves the check against login CSRF at
// both routes of the passkey sign-in. A start of another site writes no
// challenge and spends no begin. An end of another site with a valid response
// spends no failure, does not end the ceremony, and sets no cookie. Each
// refusal writes one denied audit entry.
func TestPasskeySignInRefusesAnotherSite(t *testing.T) {
	t.Parallel()

	for _, row := range hostileOriginRows() {
		t.Run("begin: "+row.name, func(t *testing.T) {
			t.Parallel()

			checkPasskeyBeginOtherSite(t, row)
		})
	}

	for _, row := range hostileBodyRows() {
		t.Run("finish: "+row.name, func(t *testing.T) {
			t.Parallel()

			checkPasskeyFinishOtherSite(t, row)
		})
	}
}

// checkPasskeyBeginOtherSite sends a start with the headers of row and checks the refusal.
func checkPasskeyBeginOtherSite(t *testing.T, row hostileSiteRow) {
	t.Helper()

	e := newPasskeySignInEnv(t)

	rec := sendWith(t, e.f.handler, signInBeginTarget, "", row.headers)
	want(t, row.name, rec, http.StatusUnauthorized, errcode.MFASignInFailed)

	if e.begins.count() != 0 || e.failures.count() != 0 {
		t.Fatalf("budgets spent: begins %d, failures %d, want 0", e.begins.count(), e.failures.count())
	}

	if got := otherSiteEntriesOf(t, e.f.store, "sign-in:passkey"); got != 1 {
		t.Fatalf("denied sign-in entries = %d, want 1", got)
	}
}

// checkPasskeyFinishOtherSite sends a valid end with the headers of row and checks the
// refusal.
func checkPasskeyFinishOtherSite(t *testing.T, row hostileSiteRow) {
	t.Helper()

	e := newPasskeySignInEnv(t)

	c := webauthntest.For(e.begin(t))

	response, err := e.auth.Assert(e.lena, c)
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	body := signInFinishBody(t, response, "")

	rec := sendWith(t, e.f.handler, signInFinishTarget, body, row.headers)
	want(t, row.name, rec, http.StatusUnauthorized, errcode.MFASignInFailed)
	noSession(t, row.name, rec)

	if e.failures.count() != 0 {
		t.Fatalf("failures = %d, want 0", e.failures.count())
	}

	if got := otherSiteEntriesOf(t, e.f.store, "sign-in:passkey"); got != 1 {
		t.Fatalf("denied sign-in entries = %d, want 1", got)
	}

	// The refusal leaves the ceremony: the same response of the console
	// signs in.
	signedIn(t, "the console after the refusal", e.post(t, signInFinishTarget, body, nil))
}
