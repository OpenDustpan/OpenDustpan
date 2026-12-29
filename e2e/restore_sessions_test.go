//go:build e2e

package e2e_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/oauth/oauthtest"
)

// TestRestoreEndsEverySession proves that no console session from before a
// restore works after it: a live session, a session that the person signed out
// after the backup, and a session of a person that an administrator disabled
// after the backup. It also proves that a sign-in that started before the
// restore, for a new session or for a new proof of a signed-in person, cannot
// finish after it. It runs a restore that replaces the access tables and a
// restore that keeps them.
func TestRestoreEndsEverySession(t *testing.T) {
	t.Parallel()

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), db)

			if env.InProcess() {
				t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
			}

			checkReady(t.Context(), t, env)

			restoreReplacesSessions(t, env)
			restoreKeepsNoSession(t, env)
		})
	}
}

// restoreReplacesSessions restores as the site administrator, in a stay in
// maintenance mode that an operator started, so the checks run before and
// after the installation leaves the mode.
func restoreReplacesSessions(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()

	var person e2ePrincipal

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("restore-disabled") + `","kind":"person"}`, http.StatusCreated,
	}, &person)

	open, signedOut, disabled := newBrowser(t, env), newBrowser(t, env), newBrowser(t, env)
	open.signIn(t)
	sess := signedOut.signIn(t)
	disabled.signInPerson(t, "restore-disabled")

	// A sign-out clears the cookie of the browser. The copy is a cookie that
	// somebody kept.
	kept := signedOut.withSameCookies(t)
	atBackup, stepUp := newPendingSignIn(t, newBrowser(t, env), ""), newPendingSignIn(t, open, "&fresh=1")
	backupID := startBackupForCheck(ctx, t, env)

	header := http.Header{"X-Dustpan-Csrf": {sess.CSRFToken}}
	if a := signedOut.do(t, signedOut.server, http.MethodPost, env.URL+"/api/server/sign-out", header); a.status !=
		http.StatusNoContent {
		t.Fatalf("sign-out = %d, want %d: %s", a.status, http.StatusNoContent, a.body)
	}

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals/" + person.ID + "/disable", "", http.StatusOK,
	}, nil)

	afterBackup := newPendingSignIn(t, newBrowser(t, env), "")

	if status, _, body := enterMaintenance(ctx, t, env, ""); status != http.StatusOK {
		t.Fatalf("enter maintenance mode = %d, want %d (%s)", status, http.StatusOK, body)
	}

	waitRestoreSucceeded(ctx, t, env, startRestoreAs(ctx, t, env, env.TokenA(), backupID))

	sessions := map[string]browser{
		"live session":                          open,
		"session signed out after the backup":   kept,
		"session of a person disabled after it": disabled,
	}

	checkSessionsEnded(t, "in maintenance mode", sessions)
	leaveMaintenance(ctx, t, env)
	checkSessionsEnded(t, "after maintenance mode", sessions)
	checkSessionEndAudit(t, env)
	checkPendingRefused(t, map[string]pendingSignIn{
		"sign-in from before the backup": atBackup, "step-up from before the backup": stepUp,
		"sign-in from before the restore": afterBackup,
	})
	open.signIn(t)
}

// restoreKeepsNoSession restores as an operator that does not hold
// server:restore-access, so the restore keeps the live access tables.
func restoreKeepsNoSession(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	operator := makeOperatorToken(ctx, t, env, "operator-sessions")

	b := newBrowser(t, env)
	b.signIn(t)

	backupID := startBackupForCheck(ctx, t, env)
	pending, stepUp := newPendingSignIn(t, newBrowser(t, env), ""), newPendingSignIn(t, b, "&fresh=1")

	waitRestoreSucceeded(ctx, t, env, startRestoreAs(ctx, t, env, operator, backupID))
	checkSessionsEnded(t, "after a restore that keeps the access tables", map[string]browser{"live session": b})
	checkPendingRefused(t, map[string]pendingSignIn{"sign-in": pending, "step-up": stepUp})
	b.signIn(t)
}

// checkSessionsEnded proves that the server refuses each session.
func checkSessionsEnded(t *testing.T, when string, sessions map[string]browser) {
	t.Helper()

	for name, b := range sessions {
		if _, status := b.session(t); status != http.StatusUnauthorized {
			t.Errorf("%s, %s: GET /api/server/session = %d, want %d", name, when, status, http.StatusUnauthorized)
		}
	}
}

// pendingSignIn is a sign-in that the identity provider answered and that the
// browser b did not bring back to the server yet.
type pendingSignIn struct {
	b        browser
	callback string
}

// newPendingSignIn starts a sign-in in b, with query added to its start.
func newPendingSignIn(t *testing.T, b browser, query string) pendingSignIn {
	t.Helper()

	b.env.IdentityProvider(t).SetUser(oauthtest.User{
		Subject: "248289761001", Name: "Alice Doe", PreferredUsername: "alice", Email: "alice@example.com",
	})

	start := b.do(t, b.server, http.MethodGet,
		b.env.URL+"/api/server/sign-in/"+e2e.SignInProvider+"?return=/console"+query, nil)
	if start.status != http.StatusFound {
		t.Fatalf("sign-in start = %d: %s", start.status, start.body)
	}

	auth := b.do(t, b.idp, http.MethodGet, start.location, nil)
	if auth.status != http.StatusFound {
		t.Fatalf("authorization = %d: %s", auth.status, auth.body)
	}

	return pendingSignIn{b: b, callback: auth.location}
}

// checkPendingRefused proves that no pending sign-in gives a session.
func checkPendingRefused(t *testing.T, pending map[string]pendingSignIn) {
	t.Helper()

	for name, p := range pending {
		back := p.b.do(t, p.b.server, http.MethodGet, p.callback, nil)

		if _, status := p.b.session(t); status != http.StatusUnauthorized {
			t.Errorf("%s: the callback after the restore = %d, and GET /api/server/session = %d, want %d",
				name, back.status, status, http.StatusUnauthorized)
		}
	}
}

// checkSessionEndAudit proves that the audit log says that the restore ended
// the sessions.
func checkSessionEndAudit(t *testing.T, env *e2e.Env) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(
		t.Context(), http.MethodGet, "/api/audit/entries?organization=@server", "",
	)
	if err != nil || status != http.StatusOK || !strings.Contains(body, `"restore:end-sessions"`) {
		t.Errorf("audit entries = %d, %v, want an entry with the action restore:end-sessions", status, err)
	}
}

// signInPerson signs the person sub in.
func (b browser) signInPerson(t *testing.T, sub string) {
	t.Helper()

	b.env.IdentityProvider(t).SetUser(oauthtest.User{
		Subject: sub, Name: sub, PreferredUsername: sub, Email: sub + "@example.com",
	})

	if back := b.signInWith(t, b.idp, e2e.SignInProvider); back.status != http.StatusSeeOther {
		t.Fatalf("callback of %s = %d, want %d: %s", sub, back.status, http.StatusSeeOther, back.body)
	}
}

// withSameCookies returns a browser that holds a copy of the cookies of b.
func (b browser) withSameCookies(t *testing.T) browser {
	t.Helper()

	server, err := url.Parse(b.env.URL)
	if err != nil {
		t.Fatalf("parse the server URL: %v", err)
	}

	other := newBrowser(t, b.env)
	other.server.Jar.SetCookies(server, b.server.Jar.Cookies(server))

	if _, status := other.session(t); status != http.StatusOK {
		t.Fatalf("session with the copied cookies = %d, want %d", status, http.StatusOK)
	}

	return other
}
