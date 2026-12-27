//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// breakGlassCLISubject is the service principal that a break-glass account makes for
// a CLI in an emergency.
const breakGlassCLISubject = "recovery-cli"

// TestBreakGlassCLI follows the steps of the guide of the break-glass accounts
// for an emergency that needs a CLI. The account gets no token of its own. Its
// console session makes a service principal, a grant that ends, and a token
// that ends. The OpenTofu CLI and the Pulumi CLI work with that token until the
// session disables the service principal. Each step has its audit entry.
func TestBreakGlassCLI(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	pulumi, err := fetcher.Install(installCtx, e2e.Pulumi(), e2e.Pulumi().Single())
	if err != nil {
		t.Fatalf("install the Pulumi CLI: %v", err)
	}

	tofu, err := fetcher.Install(installCtx, e2e.OpenTofu(), e2e.OpenTofu().Single())
	if err != nil {
		t.Fatalf("install the OpenTofu CLI: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runBreakGlassCLIOnStore(t, e2e.NewEnvWithPasskeys(t.Context(), t, tofu, db), tofu, pulumi)
		})
	}
}

// runBreakGlassCLIOnStore runs the steps on the server of env.
func runBreakGlassCLIOnStore(t *testing.T, env *e2e.Env, tofu, pulumi e2e.Install) {
	t.Helper()

	ctx := t.Context()

	// A second account keeps the rule of the last enabled account out of the way.
	ids := env.SeedBreakGlass(ctx, t, "ana", "ben")

	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/grants",
		`{"subject":"principal:`+ids[0]+`","role":"site-administrator"}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("grant the role to the break-glass account = %d, %v: %s", status, err, answer)
	}

	auth, cred := env.SeedPasskey(ctx, t, ids[0], "")
	p := newPasskeySignInClient(t, env, auth, cred)

	p.finish(t, p.finishBody(t, webauthntest.For(p.begin(t)), "the identity provider is down")).
		want(t, "break-glass sign-in", http.StatusNoContent, "")

	session := asBrowser(p.readSession(t, "break-glass:ana"))
	checkOwnCredentials(t, p.localClient, session)

	service, tok := makeRecoveryToken(t, p.localClient, session)

	runRecoveryTofu(t, env, tofu, tok.Secret)

	extra := []string{"PULUMI_ACCESS_TOKEN=" + tok.Secret}
	dir := t.TempDir()
	env.WriteFile(t, filepath.Join(dir, "Pulumi.yaml"), "name: recovery\nruntime: yaml\n")

	for _, args := range [][]string{
		{"stack", "init", e2e.Namespace + "/recovery/prod"}, {"stack", "export", "--stack", e2e.Namespace + "/recovery/prod"},
	} {
		run, runErr := env.RunAs(ctx, pulumi, dir, extra, args...)
		if runErr != nil || run.ExitCode != 0 {
			t.Fatalf("pulumi %v with the token of the service principal = %+v, %v", args, run, runErr)
		}
	}

	checkRecoveryEntries(t, env, service, tok.ID)

	p.send(t, http.MethodPost, "/api/server/principals/"+service+"/disable", "", session).
		want(t, "disable the service principal", http.StatusOK, "")

	// The whoami command can answer from the saved login of the CLI, so the check
	// reads the stack.
	after, err := env.RunAs(ctx, pulumi, dir, extra, "stack", "export", "--stack", e2e.Namespace+"/recovery/prod")
	if err != nil || after.ExitCode == 0 || !strings.Contains(after.Stderr, "requires logging in") {
		t.Fatalf("pulumi stack export after the disable = %+v, %v; want a refusal of the token", after, err)
	}
}

// checkOwnCredentials checks which credentials the session makes for its own
// account: no token and no password, but a further passkey. Each sign-in with
// that passkey is a break-glass sign-in again.
func checkOwnCredentials(t *testing.T, c localClient, session localAuth) {
	t.Helper()

	for _, tc := range []struct {
		step, path, body, code string
		status                 int
	}{
		{"make an own token", "/api/dustpan/v1/me/tokens", `{"name":"laptop"}`, "break-glass.no-access-token", http.StatusForbidden},
		{"set an own password", "/api/dustpan/v1/me/password", `{"currentPassword":"","newPassword":"` + e2ePassword + `"}`, "local-user.not-found", http.StatusNotFound},
		{"start to add an own passkey", "/api/dustpan/v1/me/passkeys/register/begin", "", "", http.StatusOK},
	} {
		c.send(t, http.MethodPost, tc.path, tc.body, session).want(t, tc.step, tc.status, tc.code)
	}
}

// makeRecoveryToken makes the service principal, its grant and its token with
// the console session of the account. The grant and the token end after 1 hour.
// It returns the ID of the service principal and the token.
func makeRecoveryToken(t *testing.T, c localClient, session localAuth) (string, e2eToken) {
	t.Helper()

	made := c.send(t, http.MethodPost, "/api/server/principals",
		`{"subject":"`+breakGlassCLISubject+`","kind":"service"}`, session)
	made.want(t, "make the service principal", http.StatusCreated, "")

	var service struct {
		CreatedAt time.Time `json:"createdAt"`
		ID        string    `json:"id"`
	}
	err := json.Unmarshal([]byte(made.body), &service)
	if err != nil || service.ID == "" || service.CreatedAt.IsZero() {
		t.Fatalf("service principal = %s (%v)", made.body, err)
	}

	// The end comes from the clock of the server.
	end := service.CreatedAt.Add(time.Hour).UTC().Format(time.RFC3339)

	c.send(t, http.MethodPost, "/api/server/namespaces/"+e2e.Namespace+"/grants",
		`{"subject":"principal:`+service.ID+`","role":"maintainer","expiresAt":"`+end+`"}`, session).
		want(t, "grant the role to the service principal", http.StatusCreated, "")

	token := c.send(t, http.MethodPost, "/api/server/principals/"+service.ID+"/tokens",
		`{"name":"recovery","expiresAt":"`+end+`"}`, session)
	token.want(t, "make the token of the service principal", http.StatusCreated, "")

	var tok e2eToken
	if err := json.Unmarshal([]byte(token.body), &tok); err != nil || tok.Secret == "" || tok.ID == "" {
		t.Fatalf("the answer to the token request holds no token (%v)", err)
	}

	return service.ID, tok
}

// runRecoveryTofu applies one configuration with the OpenTofu CLI and token.
func runRecoveryTofu(t *testing.T, env *e2e.Env, tofu e2e.Install, token string) {
	t.Helper()

	dir := env.TofuDirWithToken(t, token)

	for _, args := range [][]string{{"init", "-input=false"}, {"apply", "-input=false", "-auto-approve", "-no-color"}} {
		run, err := env.RunTofuIn(t.Context(), tofu, dir, args...)
		if err != nil || run.ExitCode != 0 {
			t.Fatalf("tofu %v with the token of the service principal = %+v, %v", args, run, err)
		}
	}
}

// checkRecoveryEntries checks that the audit log names the break-glass account
// on each of its three changes, and the service principal with its token on the
// work of the CLIs.
func checkRecoveryEntries(t *testing.T, env *e2e.Env, service, token string) {
	t.Helper()

	server, _ := env.ServerRecords(t.Context(), t)

	inNamespace, err := env.AuditEntries(t.Context(), namespace.Name(e2e.Namespace))
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	byAccount := func(action string) func(e audit.Entry) bool {
		return func(e audit.Entry) bool {
			return e.Subject == "break-glass:ana" && e.Action == action && e.Outcome == audit.OutcomeSuccess
		}
	}

	for _, tc := range []struct {
		match   func(e audit.Entry) bool
		name    string
		entries []audit.Entry
	}{
		{byAccount("server:manage-principals"), "the service principal " + service, server},
		{byAccount("principal:manage-tokens"), "the token", server},
		{byAccount("namespace:manage-access"), "the grant", inNamespace},
		{func(e audit.Entry) bool {
			return e.Subject == breakGlassCLISubject && e.TokenID == token && e.Outcome == audit.OutcomeSuccess
		}, "the work of a CLI", inNamespace},
	} {
		if !slices.ContainsFunc(tc.entries, tc.match) {
			t.Errorf("no audit entry of %s in %d entries", tc.name, len(tc.entries))
		}
	}
}
