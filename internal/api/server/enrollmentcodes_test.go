package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

// enrollmentCodeDoc is the body of an enrollment code. Code is empty except in
// the answer of the issue.
type enrollmentCodeDoc struct {
	Code      string `json:"code"`
	ID        string `json:"id"`
	Principal string `json:"principal"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
	CreatedBy string `json:"createdBy"`
	Reason    string `json:"reason"`
}

// newEnrollmentCodeFixture returns a handler with the enrollment codes over
// its store. The service checks the action with the grants of the store.
func newEnrollmentCodeFixture(t *testing.T) accessFixture {
	t.Helper()

	return newEnrollmentCodeFixtureWith(t, nil)
}

// newEnrollmentCodeFixtureWith is newEnrollmentCodeFixture with a change of the
// console sign-in after the codes.
func newEnrollmentCodeFixtureWith(
	t *testing.T, change func(in *apiserver.SignIn, st *sqlite.Store, codes *mfasvc.EnrollmentCodes),
) accessFixture {
	t.Helper()

	return newAccessFixtureSignIn(t, func(st *sqlite.Store) auditStore { return st }, nil,
		func(in *apiserver.SignIn, st *sqlite.Store) {
			authz, err := access.NewAuthorizer(access.AuthorizerConfig{
				Now: nil, Store: st, Callers: st, Collections: nil, Units: nil, Principals: st,
			})
			if err != nil {
				t.Fatalf("authorizer: %v", err)
			}

			svc, err := mfasvc.NewEnrollmentCodes(mfasvc.EnrollmentCodesConfig{
				Store: st, Audit: st, Locks: st, Now: nil, Log: nil, Authorizer: authz,
				Reach: &access.ReachConfig{
					Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: nil,
					Settings: access.FixedSettings(true), Now: nil,
				},
				FreshWindow: testFreshWindow,
				Life: func(context.Context) (time.Duration, error) {
					return mfa.DefaultEnrollmentCodeLife, nil
				},
			})
			if err != nil {
				t.Fatalf("enrollment codes: %v", err)
			}

			in.EnrollmentCodes = svc

			if change != nil {
				change(in, st, svc)
			}
		})
}

func enrollmentCodesTarget(person string) string {
	return "/api/dustpan/v1/principals/" + person + "/enrollment-codes"
}

const issueReason = `{"reason":"new laptop"}`

func decodeEnrollmentCode(t *testing.T, body []byte) enrollmentCodeDoc {
	t.Helper()

	var doc enrollmentCodeDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode the enrollment code: %v", err)
	}

	return doc
}

// TestEnrollmentCodeRoutes covers the issue, the status and the revoke of a
// code. Only the issue shows the code, and no answer goes into a cache.
func TestEnrollmentCodeRoutes(t *testing.T) {
	t.Parallel()

	f := newEnrollmentCodeFixture(t)
	carol := createRouteLocalUser(t, f)
	admin := f.freshPasskeyClient(t, "admin")
	target := enrollmentCodesTarget(carol)

	issued := admin.do(http.MethodPost, target, []byte(issueReason))
	expectPasskeyStatus(t, issued, http.StatusCreated)

	doc := decodeEnrollmentCode(t, issued.Body.Bytes())
	if doc.Code == "" || doc.Principal != carol || doc.Reason != "new laptop" {
		t.Errorf("issued = %+v, want a code for %s", doc, carol)
	}

	if got := issued.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	shown := admin.do(http.MethodGet, target, nil)
	expectPasskeyStatus(t, shown, http.StatusOK)

	if got := decodeEnrollmentCode(t, shown.Body.Bytes()); got.ID != doc.ID || got.Code != "" ||
		strings.Contains(shown.Body.String(), doc.Code) {
		t.Errorf("shown = %s, want the ID %s and no code", shown.Body.String(), doc.ID)
	}

	expectPasskeyStatus(t, admin.do(http.MethodDelete, target+"/"+doc.ID, nil), http.StatusNoContent)
	expectPasskeyStatus(t, admin.do(http.MethodGet, target, nil), http.StatusNotFound)

	actions := serverActions(t, f.store, audit.OutcomeSuccess)
	for _, action := range []string{mfasvc.ActionEnrollmentCodeIssued, mfasvc.ActionEnrollmentCodeRevoked} {
		if countOf(actions, action) != 1 {
			t.Errorf("entries %s = %d, want 1", action, countOf(actions, action))
		}
	}
}

// TestEnrollmentCodeIssueNeedsFreshStep proves that the issue refuses an
// access token and an old sign-in, also with the setting freshAuthEnabled off,
// and stores no code.
func TestEnrollmentCodeIssueNeedsFreshStep(t *testing.T) {
	t.Parallel()

	f := newEnrollmentCodeFixture(t)
	carol := createRouteLocalUser(t, f)
	target := enrollmentCodesTarget(carol)
	old := f.passkeyClientOf(t, "admin", f.sessions.Now().Add(-(session.DefaultFreshAuth + time.Minute)))

	wantFreshRefusal(t, "a token", f.asToken(t, "admin", http.MethodPost, target, []byte(issueReason)))
	wantFreshRefusal(t, "an old sign-in", old.do(http.MethodPost, target, []byte(issueReason)))

	if _, err := f.store.EnrollmentCodeOf(t.Context(), carol); err == nil {
		t.Error("a refused issue stored a code")
	}
}

// TestEnrollmentCodeRoutesNeedTheAction proves that a person with no grant
// reaches no route of the codes.
func TestEnrollmentCodeRoutesNeedTheAction(t *testing.T) {
	t.Parallel()

	f := newEnrollmentCodeFixture(t)
	carol := createRouteLocalUser(t, f)
	target := enrollmentCodesTarget(carol)
	alice := f.freshPasskeyClient(t, "alice")

	for _, c := range []struct{ method, target string }{
		{http.MethodPost, target}, {http.MethodGet, target}, {http.MethodDelete, target + "/enc-x"},
	} {
		if rec := alice.do(c.method, c.target, []byte(issueReason)); rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", c.method, rec.Code)
		}
	}
}

// TestEnrollmentCodeHostileInput sends hostile IDs and bodies to the issue.
// Each one is refused with one denial entry and no code.
func TestEnrollmentCodeHostileInput(t *testing.T) {
	t.Parallel()

	f := newEnrollmentCodeFixture(t)
	carol := createRouteLocalUser(t, f)
	admin := f.freshPasskeyClient(t, "admin")

	rows := []struct {
		name, person, body string
		status             int
	}{
		{"hostile ID", "prn-a%0d%0aX", issueReason, http.StatusNotFound},
		// The answer comes before the read of the body, so no other layer sees the ID.
		{"hostile ID and no JSON", "prn-a%0d%0aX", `x`, http.StatusNotFound},
		{"long ID", strings.Repeat("a", 4096), issueReason, http.StatusNotFound},
		{"no body", carol, "", http.StatusBadRequest},
		{"no reason", carol, `{}`, http.StatusBadRequest},
		{"unknown field", carol, `{"reason":"x","life":"999h"}`, http.StatusBadRequest},
		{"second value", carol, issueReason + `{}`, http.StatusBadRequest},
		{"line end in the reason", carol, `{"reason":"a\nb"}`, http.StatusBadRequest},
		{"long reason", carol, `{"reason":"` + strings.Repeat("a", 1025) + `"}`, http.StatusBadRequest},
		{"large body", carol, `{"reason":"` + strings.Repeat("a", 1<<16) + `"}`, http.StatusRequestEntityTooLarge},
		{"unknown person", "prn-nobody", issueReason, http.StatusBadRequest},
	}

	for i, tc := range rows {
		rec := admin.do(http.MethodPost, enrollmentCodesTarget(tc.person), []byte(tc.body))
		if rec.Code != tc.status {
			t.Errorf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.status)
		}

		got := countOf(serverActions(t, f.store, audit.OutcomeDenied), mfasvc.ActionEnrollmentCodeRefused)
		if got != i+1 {
			t.Fatalf("%s: denial entries = %d, want %d", tc.name, got, i+1)
		}
	}

	if _, err := f.store.EnrollmentCodeOf(t.Context(), carol); err == nil {
		t.Error("a refused issue stored a code")
	}
}
