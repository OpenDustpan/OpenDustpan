package server_test

import (
	"net/http"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/audit"
)

// addClassificationRule stores a rule for glob that leaves the existing persons.
func (e signInEnv) addClassificationRule(t *testing.T, glob string) {
	t.Helper()

	g, err := serviceclass.NewGlob(glob)
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	rule, err := serviceclass.CreateRule(serviceclass.RuleWrite{
		At: e.clock.Now(), Glob: g, OwnerID: "", Existing: serviceclass.ExistingSkip,
	}, "admin")
	if err != nil {
		t.Fatalf("rule: %v", err)
	}

	entry := disableEntry()
	entry.Object = serviceclass.RuleRef(rule.ID())

	if _, err := e.store.CreateClassificationRule(t.Context(), rule, entry); err != nil {
		t.Fatalf("create the rule: %v", err)
	}
}

// TestClassifiedAccountGetsANeutralAnswer signs an account in through the real
// OpenID Connect method while a rule matches its username. The first and the
// later sign-in get 403 with no session cookie, and no text of the answer tells
// that a rule or a classification exists. The audit log has a denied entry.
func TestClassifiedAccountGetsANeutralAnswer(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)
	e.addClassificationRule(t, "ali*")

	for _, name := range []string{"first sign-in", "later sign-in"} {
		binding, authURL := e.start(t, "/console/tokens")
		rec := e.callback(t, e.authorize(t, authURL), binding)
		body := rec.Body.String()

		if rec.Code != http.StatusForbidden || !strings.Contains(body, errcode.SignInRefused) {
			t.Errorf("%s = %d %s, want 403 %s", name, rec.Code, body, errcode.SignInRefused)
		}

		if c := cookieOf(rec, apiserver.SessionCookie); c != nil && c.Value != "" {
			t.Errorf("%s set a session cookie", name)
		}

		for _, word := range []string{"classif", "service", "rule", "username"} {
			if strings.Contains(strings.ToLower(body), word) {
				t.Errorf("%s tells the caller %q: %s", name, word, body)
			}
		}

		if reason, outcome := e.refusedReason(t); reason == "" || outcome != audit.OutcomeDenied {
			t.Errorf("%s: last refusal = %q %s, want a denied entry", name, reason, outcome)
		}
	}
}
