//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestProtectedMemberTokenIssue(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			checkProtectedMemberIssue(t, env)
		})
	}
}

func checkProtectedMemberIssue(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	seed := seedProtectedMembers(t, env)
	issuer, svc, operators := seed.issuer, seed.recipient, seed.groupID
	req := e2e.SessionRequest{
		Method: http.MethodPost,
		Path:   "/api/server/principals/" + svc.ID + "/tokens",
		Body:   `{"name":"ci"}`,
	}
	pat := env.PersonalToken(ctx, t, issuer.ID, "issue-test")
	restore := env.EnableFreshAuth(ctx, t)
	defer restore()
	madeID := checkInstallationIssue(t, env, issuer.ID, pat, req)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals/" + svc.ID + "/grants",
		`{"subject":"principal:` + issuer.ID + `","role":"token-manager"}`, http.StatusCreated,
	}, nil)
	rotate := e2e.SessionRequest{Method: http.MethodPost, Path: req.Path + "/" + madeID + "/rotate", Body: `{}`}
	for _, op := range []e2e.SessionRequest{req, rotate} {
		status, body := env.SessionAPIStatus(ctx, t, issuer.ID, op)
		if status != http.StatusForbidden || !strings.Contains(body, "token.outside-reach") ||
			!strings.Contains(body, operators) ||
			!strings.Contains(body, "server:backup") {
			t.Fatalf("principal holder status = %d, want the group reach refusal", status)
		}
	}
	// Membership gives the issuer the operator actions independently. A
	// successful rotation also proves the refusal did not end the old token.
	principalCall(
		ctx,
		t,
		env,
		principalStep{
			http.MethodPost,
			"/api/server/groups/" + operators + "/members",
			`{"principalID":"` + issuer.ID + `"}`,
			http.StatusCreated,
		},
		nil,
	)
	for _, op := range []e2e.SessionRequest{rotate, req} {
		status, _ := env.SessionAPIStatus(ctx, t, issuer.ID, op)
		if status != http.StatusCreated {
			t.Fatalf("covered issue status = %d, want 201", status)
		}
	}
}

type protectedMembers struct {
	issuer, recipient e2ePrincipal
	groupID           string
}

func seedProtectedMembers(t *testing.T, env *e2e.Env) protectedMembers {
	t.Helper()
	ctx := t.Context()
	env.PrepareFreshAdmin(ctx, t)
	var issuer, svc e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("issuer@example.com") + `","kind":"person"}`, http.StatusCreated,
	}, &issuer)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"ci-protected","kind":"service"}`, http.StatusCreated,
	}, &svc)
	var operators string
	for _, tc := range []struct{ name, role, id string }{
		{"issuers", "account-administrator", issuer.ID}, {"operators", "installation-operator", svc.ID},
	} {
		var group e2eGroup
		principalCall(
			ctx,
			t,
			env,
			principalStep{http.MethodPost, "/api/server/groups", `{"name":"` + tc.name + `"}`, http.StatusCreated},
			&group,
		)
		if tc.id == svc.ID {
			operators = group.ID
		}
		path := "/api/server/groups/" + group.ID
		principalCall(
			ctx,
			t,
			env,
			principalStep{http.MethodPost, path + "/members", `{"principalID":"` + tc.id + `"}`, http.StatusCreated},
			nil,
		)
		principalCall(ctx, t, env, principalStep{
			http.MethodPost, "/api/server/grants",
			`{"subject":"group:` + group.ID + `#member","role":"` + tc.role + `"}`, http.StatusCreated,
		}, nil)
		principalCall(ctx, t, env, principalStep{http.MethodGet, path, "", http.StatusOK}, &group)
		if !groupProtected(t, group) {
			t.Fatalf("group %s is not protected", tc.name)
		}
	}
	return protectedMembers{issuer: issuer, recipient: svc, groupID: operators}
}

func checkInstallationIssue(
	t *testing.T,
	env *e2e.Env,
	issuer string,
	pat e2e.PersonalToken,
	req e2e.SessionRequest,
) string {
	t.Helper()
	ctx := t.Context()
	status, body, err := env.ServerAPIStatusAs(ctx, pat.Secret, req.Method, req.Path, req.Body)
	if err != nil || status != http.StatusForbidden || !strings.Contains(body, "mfa.fresh-step-required") {
		t.Fatalf("personal token status = %d, want a fresh sign-in refusal", status)
	}
	status, body = env.SessionAPIStatus(ctx, t, issuer, req)
	if status != http.StatusForbidden || !strings.Contains(body, "token.outside-reach") ||
		!strings.Contains(body, "server:backup") {
		t.Fatalf("account administrator status = %d, want a reach refusal", status)
	}
	status, body = env.FreshAdminAPIStatus(ctx, t, req)
	var made struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &made) != nil || made.ID == "" {
		t.Fatalf("administrator issue status = %d, want 201 and a token ID", status)
	}
	return made.ID
}
