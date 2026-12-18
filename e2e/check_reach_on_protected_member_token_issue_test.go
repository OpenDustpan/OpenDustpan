//go:build e2e

package e2e_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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
	// Before the grant below: an act-as edge to the member svc covers the
	// actions of the group.
	checkProtectedMemberRule(t, env, issuer.ID, operators)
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

// checkProtectedMemberRule proves that a holder of principal:manage-tokens
// on the service principals of a namespace alone cannot make a trust rule
// for one of them when the principal is in a protected group. A rule gives the tokens of
// its principal. No API adds a principal of a namespace to a group, so the
// step plants the row, as a restored backup or a row of another version
// can hold it.
func checkProtectedMemberRule(t *testing.T, env *e2e.Env, issuerID, groupID string) {
	t.Helper()
	ctx := t.Context()
	var worker e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/principals",
		`{"subject":"ci-protected-rule"}`, http.StatusCreated,
	}, &worker)
	// The role admin on the namespace gives principal:manage-tokens on the
	// principals of the namespace, and nothing on the installation.
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + issuerID + `","role":"admin"}`, http.StatusCreated,
	}, nil)
	plantGroupMember(t, env, groupID, worker.ID)
	status, body := env.SessionAPIStatus(ctx, t, issuerID, e2e.SessionRequest{
		Method: http.MethodPost, Path: trustRulesPath,
		Body: trustRuleBody("protected", worker.ID, trustRuleSubject),
	})
	if status != http.StatusForbidden || !strings.Contains(body, "token.outside-reach") ||
		!strings.Contains(body, groupID) || !strings.Contains(body, "server:backup") {
		t.Fatalf("trust rule for a protected member = %d %s, want the group reach refusal", status, body)
	}
	status, body = env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodGet, Path: trustRulesPath, Body: "",
	})
	if status != http.StatusOK || strings.Contains(body, worker.ID) {
		t.Fatalf("rules after the refusal = %d %s, want no rule for %s", status, body, worker.ID)
	}
}

// plantGroupMember stores a membership of the principal id in the group
// with direct SQL on the database of the server.
func plantGroupMember(t *testing.T, env *e2e.Env, groupID, id string) {
	t.Helper()
	ctx, dsn := t.Context(), env.DatabaseURL(t)
	// A fixed time in the past: the membership is active from then on.
	const at = int64(1_700_000_000_000)
	if path, ok := strings.CutPrefix(dsn, "sqlite:"); ok {
		query := url.Values{}
		query.Add("_pragma", "busy_timeout(10000)")
		conn, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
		if err != nil {
			t.Fatalf("open the database: %v", err)
		}
		defer func() {
			if closeErr := conn.Close(); closeErr != nil {
				t.Errorf("close the database: %v", closeErr)
			}
		}()
		const plant = `INSERT INTO group_members (group_id, principal_id, added_at_ms) VALUES (?, ?, ?)`
		if _, err = conn.ExecContext(ctx, plant, groupID, id, at); err != nil {
			t.Fatalf("plant the member %s: %v", id, err)
		}
		return
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}
	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()
	const plant = `INSERT INTO group_members (group_id, principal_id, added_at_ms) VALUES ($1, $2, $3)`
	if _, err = conn.Exec(ctx, plant, groupID, id, at); err != nil {
		t.Fatalf("plant the member %s: %v", id, err)
	}
}
