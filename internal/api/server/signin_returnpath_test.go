package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// completeWith gives path as the return path directly to the end of a sign-in of
// usr-carol through the provider corp, and returns the answer.
func (e signInEnv) completeWith(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/sign-in/corp/callback", http.NoBody)

	err := apiserver.CompleteSignInForTest(e.handler.Handler, rec, req, session.Assertion{
		AuthTime: e.clock.Now(), ProviderID: "corp", PrincipalID: "", Subject: "usr-carol", UserName: "carol",
		Email: "", Method: session.MethodOIDC, Names: nil, Groups: nil, Factors: nil, EmailVerified: false,
		GroupsPresent: false, AuthTimeKnown: true,
	}, path)
	if err != nil {
		t.Fatalf("read the provider: %v", err)
	}

	return rec
}

// hasCarol reports whether the person usr-carol of the provider corp exists.
func (e signInEnv) hasCarol(t *testing.T) bool {
	t.Helper()

	_, err := e.store.GetPrincipalBySubject(t.Context(), session.SubjectPrefix("corp")+"usr-carol")

	return err == nil
}

// TestCompleteSignInTakesAPathOfThisServer proves that the end of a sign-in
// signs a person in and sends the browser to a path of this server.
func TestCompleteSignInTakesAPathOfThisServer(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)

	rec := e.completeWith(t, "/console/tokens")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/console/tokens" {
		t.Errorf("answer = %d to %q, want 303 to /console/tokens", rec.Code, rec.Header().Get("Location"))
	}

	if cookieOf(rec, apiserver.SessionCookie) == nil || !e.hasCarol(t) {
		t.Error("the sign-in gave no session cookie or no person")
	}
}

// TestCompleteSignInRefusesAnUnsafeReturnPath gives a hostile return path
// directly to the end of a sign-in, as if the start of the sign-in and the
// store had not checked it. The answer is an internal error with no cookie and
// no address to go to. The sign-in creates no person, and the audit log holds
// the refusal.
func TestCompleteSignInRefusesAnUnsafeReturnPath(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"protocol relative":  "//evil.example",
		"backslash":          `/\evil.example`,
		"absolute URL":       "https://evil.example/",
		"scheme only":        "https:",
		"script URL":         "javascript:alert(1)",
		"relative":           "evil",
		"line break":         "/a\r\nLocation: https://evil.example/",
		"tab before a slash": "/\t/evil.example",
		"too long":           "/" + strings.Repeat("a", 1<<14),
		"empty":              "",
	}

	for name, path := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newSignInEnv(t, true)
			rec := e.completeWith(t, path)

			if rec.Code != http.StatusInternalServerError || rec.Header().Get("Location") != "" {
				t.Errorf("answer = %d to %.40q, want 500 and no address", rec.Code, rec.Header().Get("Location"))
			}

			if n := len(rec.Header().Values("Set-Cookie")); n != 0 || e.hasCarol(t) {
				t.Errorf("the refused sign-in set %d cookies, person %t; want none", n, e.hasCarol(t))
			}

			if strings.Contains(rec.Body.String(), "evil") {
				t.Errorf("answer repeats the path: %s", rec.Body.String())
			}

			checkReturnPathEntry(t, e.serverEntries(t))
		})
	}
}

// checkReturnPathEntry fails the test when entries do not hold exactly one
// denied sign-in through the provider corp, with the reason of a refused return
// path and without the path.
func checkReturnPathEntry(t *testing.T, entries []audit.Entry) {
	t.Helper()

	denied := 0

	for i := range entries {
		en := &entries[i]
		if en.Action != session.ActionSignIn {
			continue
		}

		if en.Outcome != audit.OutcomeDenied || en.Subject != "sign-in:corp" ||
			!strings.Contains(en.Reason, "return path") || strings.Contains(en.Reason, "evil") {
			t.Errorf("entry = %+v, want a denied sign-in with the reason and no path", en)
		}

		denied++
	}

	if denied != 1 {
		t.Errorf("%d entries of the sign-in, want 1", denied)
	}
}
