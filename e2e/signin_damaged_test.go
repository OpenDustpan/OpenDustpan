//go:build e2e

package e2e_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/webauthntest"
)

// damagedProviderPath is the route of the provider that the test damages.
const damagedProviderPath = "/api/server/sign-in-providers/iap"

// TestDamagedProviderWaysIn proves that an administrator can still repair the only
// sign-in provider of an installation after damage, and that the damage does
// not turn the password sign-in on. A break-glass account and a local
// administrator sign in with a passkey, with the fresh step on. An operator on
// the server host makes a temporary administrator.
func TestDamagedProviderWaysIn(t *testing.T) {
	t.Parallel()

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	// A server with a passkey public URL needs the OpenTofu CLI.
	tofu, err := sharedFetcher(t).Install(installCtx, e2e.OpenTofu(), e2e.OpenTofu().Single())
	if err != nil {
		t.Fatalf("install the OpenTofu CLI: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runDamagedProviderOnStore(t, e2e.NewEnvWithPasskeys(t.Context(), t, tofu, db))
		})
	}
}

// runDamagedProviderOnStore runs the steps of TestDamagedProviderWaysIn on env.
func runDamagedProviderOnStore(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	c := localClient{env: env, browser: env.BrowserClient(t)}
	alice := signInAlice(t, c)
	accounts := env.SeedBreakGlass(ctx, t, "ana", "ben")

	keys := make(map[string]passkeySignInClient)

	for subject, id := range map[string]string{"break-glass:ana": accounts[0], alice.subject: alice.principal} {
		c.send(t, http.MethodPost, "/api/server/grants",
			`{"subject":"principal:`+id+`","role":"site-administrator"}`, asAdmin()).
			want(t, "grant site-administrator to "+subject, http.StatusCreated, "")

		auth, cred := env.SeedPasskey(ctx, t, id, "")
		keys[subject] = newPasskeySignInClient(t, env, auth, cred)
	}

	createDamagedProvider(t, env)
	checkOnlyDamagedLeft(t, c)
	createDamagedProvider(t, env)
	setDamagedFreshAuth(t, env)

	for subject, reason := range map[string]string{"break-glass:ana": "the only provider is damaged", alice.subject: ""} {
		p := keys[subject]

		checkPasswordStaysOff(t, c)
		p.finish(t, p.finishBody(t, webauthntest.For(p.begin(t)), reason)).
			want(t, "passkey sign-in of "+subject, http.StatusNoContent, "")

		auth := asBrowser(p.readSession(t, subject))
		repairDamagedProvider(t, p.localClient, auth)
		damageProvider(t, env)
		p.send(t, http.MethodDelete, damagedProviderPath, "", auth).
			want(t, subject+" deletes the damaged provider", http.StatusNoContent, "")
		p.send(t, http.MethodPost, "/api/server/sign-in-providers", damagedProviderBody, auth).
			want(t, subject+" makes the provider again", http.StatusCreated, "")
		damageProvider(t, env)
	}

	if !e2e.UseBinaryServer() {
		t.Log("the host command needs a stop of the server: set E2E_SERVER=binary to run that step")

		return
	}

	checkHostWayIn(t, env)
}

// damagedProviderBody makes a provider that needs no request to a test server.
const damagedProviderBody = `{"id":"iap","mode":"header","header":{"preset":"google-iap",` +
	`"audience":"/projects/1/global/backendServices/2","trustedProxies":["192.0.2.7"]}}`

// soundProvider is the part of the answer of a provider that has no damage.
const soundProvider = `"damage":""`

// createDamagedProvider makes the only provider of env and damages it.
func createDamagedProvider(t *testing.T, env *e2e.Env) {
	t.Helper()

	c := localClient{env: env, browser: env.BrowserClient(t)}
	c.send(t, http.MethodPost, "/api/server/sign-in-providers", damagedProviderBody, asAdmin()).
		want(t, "make the provider", http.StatusCreated, "")
	damageProvider(t, env)
}

// checkOnlyDamagedLeft proves that the last sound provider cannot go while the
// damaged one is enabled, and that the damaged one can. It leaves no provider.
func checkOnlyDamagedLeft(t *testing.T, c localClient) {
	t.Helper()

	const sound = "/api/server/sign-in-providers/corp"

	c.send(t, http.MethodPost, "/api/server/sign-in-providers",
		`{"id":"corp","mode":"cas",`+
			`"cas":{"serverUrl":"https://cas.example.com/cas","subjectAttribute":"uid"}}`, asAdmin()).
		want(t, "make a sound provider", http.StatusCreated, "")
	c.send(t, http.MethodPatch, sound, `{"version":1,"enabled":false}`, asAdmin()).
		want(t, "disable the last sound provider", http.StatusConflict, "local-user.no-sign-in-path")
	c.send(t, http.MethodDelete, sound, "", asAdmin()).
		want(t, "delete the last sound provider", http.StatusConflict, "local-user.no-sign-in-path")
	c.send(t, http.MethodDelete, damagedProviderPath, "", asAdmin()).
		want(t, "delete the damaged provider", http.StatusNoContent, "")
	c.send(t, http.MethodDelete, sound, "", asAdmin()).
		want(t, "delete the sound provider with no damaged one", http.StatusNoContent, "")
}

// damageProvider gives the provider a list of proxies that holds each address,
// with direct SQL. No API route writes it.
func damageProvider(t *testing.T, env *e2e.Env) {
	t.Helper()

	const change = `UPDATE sign_in_providers SET header_trusted_proxies = '["0.0.0.0/0"]' WHERE provider_id = 'iap'`

	execSQL(t, env, change)

	c := localClient{env: env, browser: env.BrowserClient(t)}

	got := c.send(t, http.MethodGet, damagedProviderPath, "", asAdmin())
	if got.status != http.StatusOK || strings.Contains(got.body, soundProvider) {
		t.Fatalf("provider = %d %s, want damage", got.status, got.body)
	}
}

// execSQL runs one change on the database of env, behind the server.
func execSQL(t *testing.T, env *e2e.Env, change string) {
	t.Helper()

	ctx, dsn := t.Context(), env.DatabaseURL(t)

	path, ok := strings.CutPrefix(dsn, "sqlite:")
	if !ok {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connect to the database: %v", err)
		}

		if _, err = conn.Exec(ctx, change); err != nil {
			t.Errorf("change the database: %v", err)
		}

		if err = conn.Close(context.WithoutCancel(ctx)); err != nil {
			t.Fatalf("close the database: %v", err)
		}

		return
	}

	query := url.Values{"_pragma": {"busy_timeout(10000)"}}

	conn, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	if _, err = conn.ExecContext(ctx, change); err != nil {
		t.Errorf("change the database: %v", err)
	}

	if err = conn.Close(); err != nil {
		t.Fatalf("close the database: %v", err)
	}
}

// setDamagedFreshAuth turns the fresh step on.
func setDamagedFreshAuth(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	read, _ := settingsRead(ctx, t, env, settingsRoute)

	resp, doc := settingsPatch(ctx, t, env, settingsReq{
		path: settingsRoute, ifMatch: read.Header.Get("ETag"), body: `{"freshAuthEnabled":true}`,
	})
	if resp.Status != http.StatusOK {
		t.Fatalf("turn the fresh step on = %d %+v, want 200", resp.Status, doc)
	}
}

// checkPasswordStaysOff proves that the good password of alice signs nobody in.
func checkPasswordStaysOff(t *testing.T, c localClient) {
	t.Helper()

	c.send(t, http.MethodPost, "/api/dustpan/v1/sign-in/password",
		`{"userName":"alice","password":"`+e2ePassword+`"}`, asBrowser("")).
		want(t, "password sign-in next to a damaged provider", http.StatusForbidden, "local-user.password-sign-in-off")
}

// repairDamagedProvider sets a sound list of proxies with the credential a.
func repairDamagedProvider(t *testing.T, c localClient, a localAuth) {
	t.Helper()

	got := c.send(t, http.MethodPatch, damagedProviderPath,
		`{"version":1,"header":{"trustedProxies":["192.0.2.8"]}}`, a)
	got.want(t, "repair the provider", http.StatusOK, "")

	if !strings.Contains(got.body, soundProvider) {
		t.Fatalf("repaired provider = %s, want no damage", got.body)
	}
}

// checkHostWayIn makes a temporary administrator with the host command. Its
// token gives no fresh step, so the repair needs a start of the server with the
// fresh step off.
func checkHostWayIn(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()

	env.StopServer(ctx, t)
	token, _ := runHostBinary(ctx, t, env, "recovery-alice")
	env.StartServer(ctx, t)

	patch := func() (int, string) {
		status, body, err := env.ServerAPIStatusAs(ctx, token, http.MethodPatch, damagedProviderPath,
			`{"version":1,"header":{"trustedProxies":["192.0.2.8"]}}`)
		if err != nil {
			t.Fatalf("repair with the token: %v", err)
		}

		return status, body
	}

	if status, body := patch(); status != http.StatusForbidden || !strings.Contains(body, "mfa.fresh-step-required") {
		t.Fatalf("repair with the fresh step on = %d %s, want 403 with mfa.fresh-step-required", status, body)
	}

	env.StopServer(ctx, t)
	env.SetFreshAuthEnabled("false")
	env.StartServer(ctx, t)

	if status, body := patch(); status != http.StatusOK || !strings.Contains(body, soundProvider) {
		t.Fatalf("repair by the temporary administrator = %d %s, want 200 and no damage", status, body)
	}
}
