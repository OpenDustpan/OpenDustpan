//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// gateBreakerRow is the part of a row of the access review that the steps read.
type gateBreakerRow struct {
	Subject     string `json:"subject"`
	Role        string `json:"role"`
	SelfGranted bool   `json:"selfGranted"`
}

// TestSiteAdministratorGivesTheBreakGlass proves that an installation that
// already needs a fresh sign-in for a grant can make the first grant of the
// break-glass of a gate in error. A site administrator who does not hold the
// break-glass gives each role in a console session and takes it away again. The
// bootstrap token stays refused, and so does an account administrator.
func TestSiteAdministratorGivesTheBreakGlass(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			siteAdministratorGivesTheBreakGlass(t, env)
		})
	}
}

// sessionCall sends one request in the console session of a person, and returns
// the status and the body.
type sessionCall func(e2e.SessionRequest) (int, string)

// The grant routes of the steps.
const (
	installationGrants = "/api/server/grants"
	namespaceGrants    = "/api/server/namespaces/" + e2e.Namespace + "/grants"
)

// breakerGrant returns the request that grants role to person under path.
func breakerGrant(path, person, role string) e2e.SessionRequest {
	return e2e.SessionRequest{
		Method: http.MethodPost, Path: path,
		Body: fmt.Sprintf(`{"subject":"principal:%s","role":%q}`, person, role),
	}
}

func siteAdministratorGivesTheBreakGlass(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	site := gateBreakerPerson(t, env, "site@example.com", "site-administrator")
	account := gateBreakerPerson(t, env, "account@example.com", "account-administrator")
	target := gateBreakerPerson(t, env, "target@example.com", "")

	disable := env.EnableFreshAuth(ctx, t)
	defer disable()

	asSite, asAccount := env.FreshSession(ctx, t, site), env.FreshSession(ctx, t, account)

	giveAndTakeAway(t, env, asSite, asAccount, breakerGrant(namespaceGrants, target, "gate-breaker"))
	giveAndTakeAway(t, env, asSite, asAccount, breakerGrant(installationGrants, target, "installation-gate-breaker"))

	expectSession(t, asSite, breakerGrant(namespaceGrants, site, "gate-breaker"), http.StatusCreated)
	expectSession(t, asSite, breakerGrant(namespaceGrants, target, "gate-breaker"), http.StatusCreated)

	reviewShowsSelfGrant(t, asSite, map[string]bool{site: true, target: false})
}

// expectSession sends req with call and returns the body. The status must be
// want.
func expectSession(t *testing.T, call sessionCall, req e2e.SessionRequest, want int) string {
	t.Helper()

	status, body := call(req)
	if status != want {
		t.Fatalf("%s %s %s = %d, want %d: %s", req.Method, req.Path, req.Body, status, want, body)
	}

	return body
}

// giveAndTakeAway makes the grant of post and ends it, both as the site
// administrator. The bootstrap token cannot make it, and the account
// administrator can neither make nor end it.
func giveAndTakeAway(t *testing.T, env *e2e.Env, asSite, asAccount sessionCall, post e2e.SessionRequest) {
	t.Helper()

	status, got, err := env.ServerAPIStatus(t.Context(), post.Method, post.Path, post.Body)
	if err != nil || status != http.StatusForbidden {
		t.Errorf("%s by the bootstrap token = %d (%v), want 403: %s", post.Body, status, err, got)
	}

	expectSession(t, asAccount, post, http.StatusForbidden)

	var made struct {
		ID string `json:"id"`
	}

	body := expectSession(t, asSite, post, http.StatusCreated)
	if err := json.Unmarshal([]byte(body), &made); err != nil || made.ID == "" {
		t.Fatalf("the grant %s = %s (%v)", post.Body, body, err)
	}

	remove := e2e.SessionRequest{Method: http.MethodDelete, Path: post.Path + "/" + made.ID, Body: ""}
	expectSession(t, asAccount, remove, http.StatusForbidden)
	expectSession(t, asSite, remove, http.StatusNoContent)
}

// reviewShowsSelfGrant proves that the access review has one row of the role
// gate-breaker for each person of want, with the mark of a self-grant in it.
func reviewShowsSelfGrant(t *testing.T, call sessionCall, want map[string]bool) {
	t.Helper()

	var review struct {
		Grants []gateBreakerRow `json:"grants"`
	}

	body := expectSession(t, call, e2e.SessionRequest{
		Method: http.MethodGet, Body: "",
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/access-review?limit=200",
	}, http.StatusOK)
	if err := json.Unmarshal([]byte(body), &review); err != nil {
		t.Fatalf("access review: %v: %s", err, body)
	}

	for person, self := range want {
		row := gateBreakerRow{Subject: "principal:" + person, Role: "gate-breaker", SelfGranted: self}
		if !slices.Contains(review.Grants, row) {
			t.Errorf("the access review has no row %+v: %+v", row, review.Grants)
		}
	}
}

// gateBreakerPerson makes a person, gives it role on the installation unless
// role is empty, and returns its ID.
func gateBreakerPerson(t *testing.T, env *e2e.Env, name, role string) string {
	t.Helper()

	var p e2ePrincipal
	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		fmt.Sprintf(`{"subject":%q,"kind":"person"}`, e2e.SignInSubject(name)), http.StatusCreated,
	}, &p)

	if role != "" {
		principalCall(t.Context(), t, env, principalStep{
			http.MethodPost, "/api/server/grants",
			fmt.Sprintf(`{"subject":"principal:%s","role":%q}`, p.ID, role), http.StatusCreated,
		}, nil)
	}

	return p.ID
}
