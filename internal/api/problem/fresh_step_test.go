package problem_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
)

// TestFreshStepRefusalNamesTheSignIn proves that the writer adds the sign-in of
// the session to a refusal of a missing fresh step that names none, and to no
// other answer.
func TestFreshStepRefusalNamesTheSignIn(t *testing.T) {
	t.Parallel()

	var in sessionauth.SignIn

	in.At, in.Provider = time.Unix(1, 0), "corp"

	for _, tc := range []struct {
		name     string
		code     string
		path     string
		want     string
		signedIn bool
		noSignIn bool
	}{
		{"a session", errcode.MFAFreshStepRequired, "", `"reauthenticate":"/api/server/sign-in/corp?fresh=1"`, true, false},
		{"a route with its own path", errcode.MFAFreshStepRequired, "/own", `"reauthenticate":"/own"`, true, false},
		{"no sign-in helps", errcode.MFAFreshStepRequired, "", "", true, true},
		{"another code", errcode.AccessDenied, "", "", true, false},
		{"no session", errcode.MFAFreshStepRequired, "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := problem.New(http.StatusForbidden, tc.code, "refused")
			p.Reauthenticate, p.NoSignIn = tc.path, tc.noSignIn

			rec := httptest.NewRecorder()
			wr := problem.Writer{Logger: slog.New(slog.DiscardHandler), KeepDenied: nil, Classify: nil}

			ctx := t.Context()
			if tc.signedIn {
				ctx = sessionauth.WithSignIn(ctx, in)
			}

			wr.WriteProblem(ctx, rec, p)

			body := rec.Body.String()
			if tc.want == "" && strings.Contains(body, "reauthenticate") || !strings.Contains(body, tc.want) {
				t.Errorf("body = %s, want %q", body, tc.want)
			}
		})
	}
}

// TestFactorStepNamesNoSignInThatCannotHelp proves that the refusal of a factor
// step with no path stays without one: the writer does not add the sign-in of the
// session, which would give no step.
func TestFactorStepNamesNoSignInThatCannotHelp(t *testing.T) {
	t.Parallel()

	var in sessionauth.SignIn

	in.At, in.Provider = time.Unix(1, 0), "corp"

	for path, want := range map[string]bool{"": false, "/own": true} {
		p, ok := problem.FactorStep(&sessionauth.FactorStepError{Path: path})
		if !ok {
			t.Fatal("the refusal of a factor step has no answer")
		}

		rec := httptest.NewRecorder()
		wr := problem.Writer{Logger: slog.New(slog.DiscardHandler), KeepDenied: nil, Classify: nil}
		wr.WriteProblem(sessionauth.WithSignIn(t.Context(), in), rec, p)

		if got := strings.Contains(rec.Body.String(), "reauthenticate"); got != want {
			t.Errorf("path %q: body = %s, want a path to a sign-in %t", path, rec.Body, want)
		}
	}
}
