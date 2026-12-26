//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
)

// TestTokenExpiryWarnings proves the expiry warnings of ADR 53, decision 11,
// through the server, on each store:
//
//   - the API field expiryWarning of a token: none, soon or imminent,
//   - the response header Dustpan-Token-Expires-At on each answer to a token
//     that warns, and none for a token far from its expiry or for the
//     bootstrap admin token,
//   - with E2E_SERVER=binary, the warning that the opendustpan CLI prints on
//     stderr when it reads that header.
//
// The tool CLIs do not show a server warning (RFC 20 keeps that open), so
// the steps call the API and the opendustpan CLI only.
func TestTokenExpiryWarnings(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	version := e2e.Pulumi().Single()
	if version == "" {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, e2e.Pulumi(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, version, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runTokenExpiryOnStore(t, cli, db)
		})
	}
}

// expiryHeader is the response header of the expiry warning.
const expiryHeader = "Dustpan-Token-Expires-At"

// runTokenExpiryOnStore runs the expiry warning steps on one store.
func runTokenExpiryOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)

	var service e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals", `{"subject":"ci-deploy","kind":"service"}`, http.StatusCreated,
	}, &service)

	soon := createExpiringToken(ctx, t, env, service, 10*24*time.Hour)
	imminent := createExpiringToken(ctx, t, env, service, 2*24*time.Hour)
	far := createExpiringToken(ctx, t, env, service, 30*24*time.Hour)

	for tok, want := range map[*e2eToken]string{&soon: "soon", &imminent: "imminent", &far: "none"} {
		var got struct {
			ExpiryWarning string `json:"expiryWarning"`
		}
		principalCall(
			ctx,
			t,
			env,
			principalStep{http.MethodGet, "/api/server/tokens/" + tok.ID, "", http.StatusOK},
			&got,
		)

		if got.ExpiryWarning != want {
			t.Fatalf("token %s expiryWarning = %q, want %q", tok.Name, got.ExpiryWarning, want)
		}
	}

	resp, err := env.ServerAPIHeadersAs(ctx, imminent.Secret, "/api/server/principals")
	if err != nil {
		t.Fatalf("sign in with the imminent token: %v", err)
	}

	if resp.Status != http.StatusForbidden || resp.Header.Get(expiryHeader) == "" {
		t.Fatalf("answer to the imminent token = %d with %s %q; want 403 with the header",
			resp.Status, expiryHeader, resp.Header.Get(expiryHeader))
	}

	if _, parseErr := time.Parse(time.RFC3339, resp.Header.Get(expiryHeader)); parseErr != nil {
		t.Fatalf("%s %q is not RFC 3339: %v", expiryHeader, resp.Header.Get(expiryHeader), parseErr)
	}

	resp, err = env.ServerAPIHeadersAs(ctx, far.Secret, "/api/server/principals")
	if err != nil || resp.Header.Get(expiryHeader) != "" {
		t.Fatalf("answer to the far token has %s %q (%v), want none", expiryHeader, resp.Header.Get(expiryHeader), err)
	}

	checkExpiringOwnList(ctx, t, env)
	checkCLIExpiryWarning(ctx, t, env, soon.Secret, far.Secret)
}

// checkExpiringOwnList reads the warning with a personal token. The token
// used for the request has 60 days left and must stay out of the list.
func checkExpiringOwnList(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	var person e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("expiry-warning") + `","kind":"person"}`, http.StatusCreated,
	}, &person)

	session := env.FreshSession(ctx, t, person.ID)
	create := func(name string, lifetime time.Duration) e2e.PersonalToken {
		expires := time.Now().Add(lifetime).UTC().Format(time.RFC3339)
		status, body := session(e2e.SessionRequest{
			Method: http.MethodPost, Path: "/api/dustpan/v1/me/tokens",
			Body: `{"name":"` + name + `","expiresAt":"` + expires + `"}`,
		})
		if status != http.StatusCreated {
			t.Fatalf("create %s token = %d, want 201", name, status)
		}

		var tok e2e.PersonalToken
		if err := json.Unmarshal([]byte(body), &tok); err != nil || tok.ID == "" || tok.Secret == "" {
			t.Fatalf("decode %s token: %v", name, err)
		}

		return tok
	}

	soon := create("soon", 10*24*time.Hour)
	far := create("far", 60*24*time.Hour)

	status, body, err := env.ServerAPIStatusAs(
		ctx,
		far.Secret,
		http.MethodGet,
		"/api/dustpan/v1/me/tokens?status=expiring",
		"",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("list expiring own tokens = %d, %v, want 200", status, err)
	}

	type warningToken struct {
		ID      string `json:"id"`
		Warning string `json:"expiryWarning"`
	}
	var page struct {
		Tokens        []warningToken `json:"tokens"`
		NextPageToken string         `json:"nextPageToken"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("decode expiring own tokens: %v", err)
	}

	if len(page.Tokens) != 1 || page.Tokens[0].ID != soon.ID || page.Tokens[0].Warning != "soon" ||
		page.NextPageToken != "" {
		t.Fatalf("expiring own tokens = %+v, want only %s with warning soon", page, soon.ID)
	}
}

// TestTokenExpiryEnforcement proves, through the server and the Pulumi CLI on
// each store, that an expired access token of a person stops working with the
// plain 401, that the refusal writes an audit entry with the reason and the
// token ID, and that the own list finds the token with status=ended. The
// in-process server shares a test clock that the step moves; with
// E2E_SERVER=binary the step waits for a short real expiry.
func TestTokenExpiryEnforcement(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	version := e2e.Pulumi().Single()
	if version == "" {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, e2e.Pulumi(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, version, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runTokenExpiryEnforcementOnStore(t, cli, db)
		})
	}
}

// runTokenExpiryEnforcementOnStore runs the enforcement steps on one store.
func runTokenExpiryEnforcementOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)

	var person e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("expiry-enforcement") + `","kind":"person"}`, http.StatusCreated,
	}, &person)

	expiry := newTokenExpiry(t, env)
	session := env.FreshSession(ctx, t, person.ID)

	status, body := session(e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/dustpan/v1/me/tokens",
		Body: `{"name":"short","expiresAt":"` + expiry.at.Format(time.RFC3339) + `"}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("make the short token = %d: %s", status, body)
	}

	var tok e2e.PersonalToken
	if err := json.Unmarshal([]byte(body), &tok); err != nil || tok.Secret == "" {
		t.Fatalf("decode the short token: %v: %s", err, body)
	}

	// The CLI keeps the answer of whoami for a while, so the steps list the
	// stacks: that call reaches the server each time.
	withToken := []string{"PULUMI_ACCESS_TOKEN=" + tok.Secret}

	res, err := env.Run(ctx, withToken, "stack", "ls", "--non-interactive")
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("pulumi stack ls before the expiry = %+v, %v, want success", res, err)
	}

	expiry.pass(t)

	res, err = env.Run(ctx, withToken, "stack", "ls", "--non-interactive")
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("pulumi stack ls after the expiry = %+v, %v, want a failure", res, err)
	}

	checkExpiredTokenEntry(ctx, t, env, tok)
	checkEndedList(t, env.FreshSession(ctx, t, person.ID), tok.ID)
	checkEndedListGuide(ctx, t, env, person.ID, tok.ID)
}

// binaryTokenLifetime is the lifetime of the short token on the server binary.
// The binary keeps the real time, so the step waits for the expiry. The
// lifetime leaves time for one run of the Pulumi CLI before the expiry.
const binaryTokenLifetime = 30 * time.Second

// tokenExpiry is the expiry of the short token and the way to pass it: the
// in-process server shares a test clock that the step moves, and the server
// binary keeps the real time, so the step waits.
type tokenExpiry struct {
	at    time.Time
	clock *e2e.TestClock
}

// newTokenExpiry returns the expiry of the short token on the server of env.
func newTokenExpiry(t *testing.T, env *e2e.Env) tokenExpiry {
	t.Helper()

	if env.SharesClock() {
		clock := env.Clock(t)

		return tokenExpiry{at: clock.Now().Add(time.Hour).UTC().Truncate(time.Second), clock: clock}
	}

	// The expiry is a whole second, so the wait starts after the rounding.
	return tokenExpiry{at: time.Now().Add(binaryTokenLifetime).UTC().Truncate(time.Second), clock: nil}
}

// pass moves the time of the server past the expiry.
func (e tokenExpiry) pass(t *testing.T) {
	t.Helper()

	if e.clock != nil {
		e.clock.Advance(2 * time.Hour)

		return
	}

	wait := time.Until(e.at) + time.Second
	if wait <= 0 {
		return
	}

	select {
	case <-time.After(wait):
	case <-t.Context().Done():
		t.Fatalf("wait for the expiry of the short token: %v", t.Context().Err())
	}
}

// checkExpiredTokenEntry proves that the audit log holds the entry of the
// refusal of the expired token: the action, the reason expired and the token
// ID, and nothing of the secret.
func checkExpiredTokenEntry(ctx context.Context, t *testing.T, env *e2e.Env, tok e2e.PersonalToken) {
	t.Helper()

	// The server writes the entry after the answer of the refusal.
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for waitCtx.Err() == nil {
		entries, _ := env.ServerRecords(ctx, t)

		for i := range entries {
			e := &entries[i]
			if e.Action != "token:authenticate" || e.Reason != "expired" || e.TokenID != tok.ID {
				continue
			}

			if e.Outcome != audit.OutcomeDenied || strings.Contains(e.Subject+e.Reason+e.Object, tok.Secret) {
				t.Fatalf("entry of the expired token = %+v, want outcome denied and no secret", *e)
			}

			return
		}

		select {
		case <-tick.C:
		case <-waitCtx.Done():
		}
	}

	t.Fatalf("no entry of token:authenticate with the reason expired for %s", tok.ID)
}

// endedListPage is the guide that names the command of the ended tokens.
const endedListPage = "docs/guides/access-tokens.md"

// checkEndedListGuide runs the command of the guide that lists the ended own
// tokens, as written. Only the address of the server and the token are of the
// test server.
func checkEndedListGuide(ctx context.Context, t *testing.T, env *e2e.Env, principalID, id string) {
	t.Helper()

	command := guideCommand(t, endedListPage, "/api/dustpan/v1/me/tokens?status=ended")
	cmd := exec.CommandContext(ctx, "bash", "-s")
	cmd.Stdin = strings.NewReader(strings.ReplaceAll(command, "https://dustpan.example.com", env.URL))
	cmd.Env = append(os.Environ(),
		"TOKEN="+env.PersonalToken(ctx, t, principalID, "guide").Secret, "CURL_CA_BUNDLE="+env.CABundle())

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the command of %s failed: %v", endedListPage, err)
	}

	var list ownTokenList
	if err := json.Unmarshal(out, &list); err != nil || len(list.Tokens) != 1 || list.Tokens[0].ID != id {
		t.Fatalf("the command of %s answers %s (%v), want the one token %s", endedListPage, out, err, id)
	}
}

// guideCommand returns the shell block of page that holds text.
func guideCommand(t *testing.T, page, text string) string {
	t.Helper()

	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatalf("open the repository: %v", err)
	}

	data, readErr := root.ReadFile(page)
	if closeErr := root.Close(); readErr != nil || closeErr != nil {
		t.Fatalf("read %s: %v %v", page, readErr, closeErr)
	}

	for i, block := range strings.Split(string(data), "```sh\n") {
		command, _, closed := strings.Cut(block, "```")
		if i > 0 && closed && strings.Contains(command, text) {
			return command
		}
	}

	t.Fatalf("%s holds no command with %s", page, text)

	return ""
}

// checkEndedList proves that the own list with status=ended holds the token.
func checkEndedList(t *testing.T, session func(e2e.SessionRequest) (int, string), id string) {
	t.Helper()

	status, body := session(e2e.SessionRequest{
		Method: http.MethodGet, Path: "/api/dustpan/v1/me/tokens?status=ended", Body: "",
	})
	if status != http.StatusOK {
		t.Fatalf("list the ended own tokens = %d: %s", status, body)
	}

	var list ownTokenList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode the ended own tokens %q: %v", body, err)
	}

	if len(list.Tokens) != 1 || list.Tokens[0].ID != id {
		t.Fatalf("ended own tokens = %s, want the one token %s", body, id)
	}
}

// createExpiringToken makes a token of service that expires after lifetime.
func createExpiringToken(
	ctx context.Context, t *testing.T, env *e2e.Env, service e2ePrincipal, lifetime time.Duration,
) e2eToken {
	t.Helper()

	expires := time.Now().Add(lifetime).UTC().Format(time.RFC3339)

	var tok e2eToken
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/service-tokens",
		`{"principalID":"` + service.ID + `","name":"` + lifetime.String() + `","expiresAt":"` + expires + `"}`,
		http.StatusCreated,
	}, &tok)

	return tok
}

// checkCLIExpiryWarning runs `opendustpan namespace create` with each token:
// the principal has no grant, so the command fails, and with the token that
// warns it prints the warning once on stderr first. It needs the binary
// server, which builds the CLI.
func checkCLIExpiryWarning(ctx context.Context, t *testing.T, env *e2e.Env, warns, quiet string) {
	t.Helper()

	if !e2e.UseBinaryServer() {
		t.Log("skip the CLI warning step: it needs E2E_SERVER=binary")

		return
	}

	run := func(token string) e2e.BinaryResult {
		return env.RunBinaryWithEnv(ctx, t, []string{"DUSTPAN_ADMIN_TOKEN=" + token},
			"namespace", "create", "--server", env.BackendURL(t), "--ca-file", env.BackendCertFile(t), "expiring")
	}

	got := run(warns)
	if strings.Count(got.Stderr, "warning: the access token expires at") != 1 || strings.Contains(got.Stderr, warns) {
		t.Fatalf("CLI stderr with a token that warns = %q, want one warning that does not name the token", got.Stderr)
	}

	if got = run(quiet); strings.Contains(got.Stderr, "warning:") {
		t.Fatalf("CLI stderr with a token far from its expiry = %q, want no warning", got.Stderr)
	}
}
