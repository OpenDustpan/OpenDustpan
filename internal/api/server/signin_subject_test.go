package server_test

import (
	"net/http"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/oauth/oauthtest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestProviderRefusesASubjectClaim proves that no request can name the claim
// that identifies a person: a create and a change with claims.subject answer
// 400 and store nothing, also when the claim is sub.
func TestProviderRefusesASubjectClaim(t *testing.T) {
	t.Parallel()

	e := newProviderEnv(t)

	for _, claim := range []string{"id", "email", "sub", ""} {
		body := strings.Replace(e.hubBody(), `,"autoCreate"`, `,"claims":{"subject":"`+claim+`"},"autoCreate"`, 1)

		rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("create with the subject claim %q = %d %s, want 400", claim, rec.Code, rec.Body.String())
		}
	}

	if rec := e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/hub", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("read after the refused creates = %d %s, want 404", rec.Code, rec.Body.String())
	}

	created := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", e.hubBody())
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", created.Code, created.Body.String())
	}

	before := e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/hub", "").Body.String()

	for _, claims := range []string{`{"subject":"id"}`, `{"subject":"sub","name":"login"}`, `{"subject":null}`} {
		rec := e.adminDo(t, http.MethodPatch, "/api/server/sign-in-providers/hub", `{"version":1,"claims":`+claims+`}`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("change to the claims %s = %d %s, want 400", claims, rec.Code, rec.Body.String())
		}
	}

	if after := e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/hub", "").Body.String(); after != before {
		t.Fatalf("a refused change changed the provider:\n%s\n%s", before, after)
	}
}

// TestCallbackSubjectMissingAnswersGeneric proves that a callback whose
// user-info answer has no sub claim answers the one generic text of a failed
// sign-in, starts no session, makes no principal, and writes one audit entry
// that names the cause.
func TestCallbackSubjectMissingAnswersGeneric(t *testing.T) {
	t.Parallel()

	e := newProviderEnv(t)

	var faults oauthtest.Faults

	faults.UserinfoBody = `{"id":12345,"name":"Mona","preferred_username":"mona","email":"mona@example.com"}`

	// The provider uses HTTP on a loopback host, so the HTTP client of the
	// environment reaches it.
	idp := oauthtest.New(t, oauthtest.Config{
		Now: e.clock.Now, ClientID: "dustpan-nosub", ClientSecret: hubSecret,
		RedirectURI: signInBase + "/api/server/sign-in/nosub/callback",
		Algorithm:   oauthtest.RS256, User: alice(), Mode: oauthtest.ModeOAuth, Faults: faults, TLS: false,
	})

	body := `{"id":"nosub","mode":"oauth","clientID":"dustpan-nosub","clientSecret":"` + hubSecret +
		`","authorizationURL":"` + idp.AuthorizationEndpoint() + `","tokenURL":"` + idp.TokenEndpoint() +
		`","userinfoURL":"` + idp.UserinfoEndpoint() + `","autoCreate":true}`

	if rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", body); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
	}

	binding, back := e.authorizeWith(t, idp, "nosub")

	cb := e.get(t, "/api/server/sign-in/nosub/callback?"+back.Encode(), binding)
	if cb.Code != http.StatusBadRequest ||
		!strings.Contains(cb.Body.String(), "sign-in failed: start the sign-in again") {
		t.Fatalf("callback = %d %s, want the generic 400", cb.Code, cb.Body.String())
	}

	if strings.Contains(cb.Body.String(), "subject") || cookieOf(cb, apiserver.SessionCookie) != nil {
		t.Fatalf("callback = %s, want no cause in the answer and no session cookie", cb.Body.String())
	}

	e.checkOneRefusal(t, "nosub", "sign-in.subject-missing")
}

// checkOneRefusal fails unless the audit log holds exactly one refused
// sign-in through the provider id, a failure with the reason want.
func (e signInEnv) checkOneRefusal(t *testing.T, id, want string) audit.Entry {
	t.Helper()

	var found []audit.Entry

	entries := e.serverEntries(t)
	for i := range entries {
		en := &entries[i]
		if en.Action == session.ActionSignIn && en.Outcome != audit.OutcomeSuccess &&
			en.Object == session.ProviderRef(id) {
			found = append(found, *en)
		}
	}

	if len(found) != 1 {
		t.Fatalf("the audit log holds %d refused sign-ins through %s, want 1", len(found), id)
	}

	reason := ""

	for _, c := range found[0].Changes {
		if c.Key == "reason" {
			reason = c.New
		}
	}

	if reason != want || found[0].Outcome != audit.OutcomeFailure {
		t.Fatalf("audit reason = %q %s, want %q failure", reason, found[0].Outcome, want)
	}

	return found[0]
}
