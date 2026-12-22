package server_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// signInOriginCase is one request to the password sign-in of a local user,
// with the headers that a page of another site, the console or a client that
// is not a browser sends.
type signInOriginCase struct {
	headers map[string]string
	name    string
	body    string
	want    signInOriginAnswer
}

// passes is the answer of a request that the check lets through.
func passes() signInOriginAnswer {
	return signInOriginAnswer{status: http.StatusNoContent, code: "", reason: ""}
}

// signInOriginCases returns the requests of TestPasswordSignInRefusesAnotherSite.
// Each hostile request carries the right password of carol.
func signInOriginCases() []signInOriginCase {
	const evil = "https://evil.example"

	// A page of another site can send this exact body as text/plain with
	// fetch in the mode no-cors, with no CORS preflight.
	jsonBody := `{"userName":"carol","password":"` + routePassword + `"}`

	return []signInOriginCase{
		{
			name: "a text/plain request of another site",
			body: jsonBody,
			want: fromOtherSite(),
			headers: map[string]string{
				"Content-Type": "text/plain", "Origin": evil, "Sec-Fetch-Site": "cross-site",
			},
		},
		{name: "a URL-encoded form", body: jsonBody, want: notJSON(), headers: map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
		}},
		{name: "a multipart form", body: jsonBody, want: notJSON(), headers: map[string]string{
			"Content-Type": "multipart/form-data; boundary=x",
		}},
		{name: "no media type", body: jsonBody, want: notJSON(), headers: map[string]string{}},
		{name: "JSON from a foreign origin", body: jsonBody, want: fromOtherSite(), headers: map[string]string{
			"Content-Type": "application/json", "Origin": evil,
		}},
		{name: "JSON from the null origin", body: jsonBody, want: fromOtherSite(), headers: map[string]string{
			"Content-Type": "application/json", "Origin": "null",
		}},
		{name: "JSON marked cross-site", body: jsonBody, want: fromOtherSite(), headers: map[string]string{
			"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site",
		}},
		{name: "JSON from the console", body: jsonBody, want: passes(), headers: map[string]string{
			"Content-Type": "application/json", "Origin": signInBase, "Sec-Fetch-Site": "same-origin",
		}},
		{
			name: "JSON of a client that is not a browser", body: jsonBody, want: passes(),
			headers: map[string]string{"Content-Type": "application/json"},
		},
	}
}

// TestPasswordSignInRefusesAnotherSite proves the check against login CSRF at
// the route of the password sign-in of a local user: a request that another
// site can send gets the answer of its own cause, no cookie, and spends no
// unit of the password budget, also with the right password. A request of
// the console or of a client that is not a browser signs in.
func TestPasswordSignInRefusesAnotherSite(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	createRouteLocalUser(t, f)

	for _, tc := range signInOriginCases() {
		before := f.passwords.count()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/dustpan/v1/sign-in/password",
			strings.NewReader(tc.body))
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}

		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)

		if tc.want.status == http.StatusNoContent {
			if rec.Code != http.StatusNoContent {
				t.Fatalf("%s: answer = %d %s, want 204", tc.name, rec.Code, rec.Body.String())
			}

			continue
		}

		tc.want.check(t, tc.name, rec)

		if f.passwords.count() != before {
			t.Fatalf("%s: the refusal spent the budget (%d to %d)", tc.name, before, f.passwords.count())
		}
	}
}

// TestPasswordSignInOfAnotherSiteIsAudited proves that each refusal of the
// check against login CSRF writes one denied audit entry of the installation:
// the action of a sign-in, the sign-in route as the subject, and the reason.
// Each row has a fresh handler, so the limiter of the denial recorder does not
// count one row in the window of another. A sign-in of the console writes no
// denied entry.
func TestPasswordSignInOfAnotherSiteIsAudited(t *testing.T) {
	t.Parallel()

	for _, tc := range signInOriginCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			createRouteLocalUser(t, f)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/dustpan/v1/sign-in/password",
				strings.NewReader(tc.body))
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}

			f.handler.ServeHTTP(httptest.NewRecorder(), req)

			want := 1
			if tc.want.status == http.StatusNoContent {
				want = 0
			}

			if got := otherSiteEntries(t, f, tc.want.reason); got != want {
				t.Fatalf("denied sign-in entries = %d, want %d", got, want)
			}
		})
	}
}

// otherSiteEntries counts the denied entries of a sign-in with a reason that
// starts with reason in the installation scope of f, whatever their subject,
// and fails t for an entry whose subject is not the fixed sign-in route.
func otherSiteEntries(t *testing.T, f accessFixture, reason string) int {
	t.Helper()

	n := 0

	entries := serverEntries(t, f.store)
	for i := range entries {
		e := &entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == session.ActionSignIn &&
			strings.HasPrefix(e.Subject, "sign-in:") && strings.HasPrefix(e.Reason, reason) {
			if e.Subject != "sign-in:local" {
				t.Errorf("denied sign-in entry with the subject %q, want the fixed route sign-in:local", e.Subject)
			}

			n++
		}
	}

	return n
}

// TestPasswordSignInOfAnotherSiteHasABoundedAudit proves the bound of the
// audit of the check against login CSRF: 50 refusals of one client with 50
// Origins write exactly one denied entry. The key of the limiter holds the
// fixed sign-in route and the address of the client, so nothing else that the
// caller sends can open a new key and a new entry. A second client in the same
// window gets its own entry, with its own source address, so a flood of the
// first client cannot hide it.
func TestPasswordSignInOfAnotherSiteHasABoundedAudit(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	for i := range 50 {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/dustpan/v1/sign-in/password",
			strings.NewReader(`{"userName":"carol","password":"`+routePassword+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", fmt.Sprintf("https://evil-%d.example", i))
		req.RemoteAddr = "198.51.100.1:4000"

		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("refusal %d = %d %s, want 403", i, rec.Code, rec.Body.String())
		}
	}

	if got := otherSiteEntries(t, f, fromOtherSite().reason); got != 1 {
		t.Fatalf("denied sign-in entries after 50 refusals = %d, want 1", got)
	}

	other := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/dustpan/v1/sign-in/password",
		strings.NewReader(`{"userName":"carol","password":"`+routePassword+`"}`))
	other.Header.Set("Content-Type", "application/json")
	other.Header.Set("Origin", "https://evil.example")
	other.RemoteAddr = "203.0.113.9:4000"

	f.handler.ServeHTTP(httptest.NewRecorder(), other)

	if got := otherSiteEntries(t, f, fromOtherSite().reason); got != 2 {
		t.Fatalf("denied sign-in entries after a second client = %d, want 2", got)
	}

	if !hasSourceIP(serverEntries(t, f.store), "203.0.113.9") {
		t.Fatal("no entry names the source address of the second client")
	}
}

// hasSourceIP reports whether an entry of entries names ip as its source.
func hasSourceIP(entries []audit.Entry, ip string) bool {
	for i := range entries {
		if entries[i].SourceIP == ip {
			return true
		}
	}

	return false
}
