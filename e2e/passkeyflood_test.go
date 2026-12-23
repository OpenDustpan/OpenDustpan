//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/webauthntest"
)

const (
	// floodRequests is the count of the bad ends, and of the starts, of one
	// address.
	floodRequests = 1000
	// floodWorkers is the count of the clients that send at the same time.
	floodWorkers = 200
	// floodEntries is more than the audit entries that such a flood makes: one
	// for each of the 20 failures of the budget, and a few that count the others.
	floodEntries = 60
)

// TestPasskeySignInFlood floods the passkey sign-in of each store from the
// address of a break-glass account: 1,000 ends that fail, and then 1,000 starts.
// The break-glass account signs in after each of them.
func TestPasskeySignInFlood(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	version := e2e.OpenTofu().Single()
	if version == "" {
		t.Fatal("the OpenTofu tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	tofu, err := fetcher.Install(installCtx, e2e.OpenTofu(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.OpenTofu().Name, version, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runPasskeyFloodOnStore(t, e2e.NewEnvWithPasskeys(t.Context(), t, tofu, db))
		})
	}
}

// runPasskeyFloodOnStore runs the steps of the flood on the server of env.
func runPasskeyFloodOnStore(t *testing.T, env *e2e.Env) {
	t.Helper()

	ids := env.SeedBreakGlass(t.Context(), t, "ana", "ben")
	auth, cred := env.SeedPasskey(t.Context(), t, ids[0], "")

	stranger, err := webauthntest.NewCredential([]byte("prn-stranger"), false)
	if err != nil {
		t.Fatalf("make the credential: %v", err)
	}

	signIn := func(what string) {
		t.Helper()

		p := newPasskeySignInClient(t, env, auth, cred)
		body := p.finishBody(t, webauthntest.For(p.begin(t)), "the identity provider is down")
		p.finish(t, body).want(t, what, http.StatusNoContent, "")
		p.readSession(t, "break-glass:ana")
	}

	flood(t, env, func(ctx context.Context, i int, browser *http.Client) error {
		if i%2 == 0 {
			return strangerEnd(ctx, env, browser, auth, stranger)
		}

		// An end with no challenge.
		return floodEnd(ctx, env, browser, "{}", http.StatusUnauthorized, http.StatusTooManyRequests)
	})
	signIn("break-glass sign-in after 1,000 bad ends")

	flood(t, env, func(ctx context.Context, _ int, browser *http.Client) error {
		_, err := floodStart(ctx, env, browser)

		return err
	})
	signIn("break-glass sign-in after 1,000 starts")

	entries, _ := env.ServerRecords(t.Context(), t)
	refused := 0

	for i := range entries {
		if entries[i].Subject == "sign-in:passkey" {
			refused++
		}
	}

	if refused == 0 || refused > floodEntries {
		t.Errorf("audit entries of the flood = %d, want 1 to %d", refused, floodEntries)
	}
}

// flood runs send for floodRequests requests with floodWorkers clients.
func flood(t *testing.T, env *e2e.Env, send func(ctx context.Context, i int, browser *http.Client) error) {
	t.Helper()

	next := make(chan int, floodRequests)
	for i := range floodRequests {
		next <- i
	}

	close(next)

	var done sync.WaitGroup

	for range floodWorkers {
		browser := env.BrowserClient(t)

		done.Go(func() {
			for i := range next {
				if err := send(t.Context(), i, browser); err != nil {
					t.Errorf("request %d of the flood: %v", i+1, err)
				}
			}
		})
	}

	done.Wait()

	if t.Failed() {
		t.FailNow()
	}
}

// floodPost sends a POST of a browser and returns the status and the body.
func floodPost(ctx context.Context, env *e2e.Env, browser *http.Client, path, body string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, "", fmt.Errorf("make the request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	resp, err := browser.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("send the request: %w", err)
	}

	raw, readErr := io.ReadAll(resp.Body)

	if closeErr := resp.Body.Close(); closeErr != nil {
		return 0, "", fmt.Errorf("close the answer: %w", closeErr)
	}

	if readErr != nil {
		return 0, "", fmt.Errorf("read the answer: %w", readErr)
	}

	return resp.StatusCode, string(raw), nil
}

// floodStart starts a sign-in and returns its challenge. The server may slow
// the start, but it never refuses it.
func floodStart(ctx context.Context, env *e2e.Env, browser *http.Client) ([]byte, error) {
	status, answer, err := floodPost(ctx, env, browser, "/api/dustpan/v1/sign-in/passkey/begin", "")
	if err != nil {
		return nil, err
	}

	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: start = %d: %s", errFloodAnswer, status, answer)
	}

	challenge, err := webauthntest.ChallengeOf([]byte(answer))
	if err != nil {
		return nil, fmt.Errorf("challenge: %w", err)
	}

	return challenge, nil
}

// strangerEnd ends a sign-in with a challenge of its own start and with cred, a
// credential that the server does not know.
func strangerEnd(
	ctx context.Context, env *e2e.Env, browser *http.Client, auth *webauthntest.Authenticator,
	cred *webauthntest.Credential,
) error {
	challenge, err := floodStart(ctx, env, browser)
	if err != nil {
		return err
	}

	// Assert changes the counter of its credential, so each end has a copy.
	mine := *cred

	response, err := auth.Assert(&mine, webauthntest.For(challenge))
	if err != nil {
		return fmt.Errorf("assert: %w", err)
	}

	// A valid challenge is never refused for the budget of the address.
	return floodEnd(ctx, env, browser, `{"response":`+string(response)+`}`,
		http.StatusUnauthorized, http.StatusServiceUnavailable)
}

// floodEnd sends the end body and fails unless the status is one of allowed.
func floodEnd(ctx context.Context, env *e2e.Env, browser *http.Client, body string, allowed ...int) error {
	status, answer, err := floodPost(ctx, env, browser, "/api/dustpan/v1/sign-in/passkey/finish", body)
	if err != nil {
		return err
	}

	if !slices.Contains(allowed, status) {
		return fmt.Errorf("%w: end = %d: %s", errFloodAnswer, status, answer)
	}

	return nil
}

// errFloodAnswer reports an answer that the flood must not get.
var errFloodAnswer = errors.New("answer not expected")

// checkReplayOnAnotherServer signs p in, starts the server again on the same
// database, and sends the same response with the same challenge cookie. The new
// process holds no memory of the used challenge, so the record in the database
// must refuse it.
func checkReplayOnAnotherServer(t *testing.T, env *e2e.Env, p passkeySignInClient) {
	t.Helper()

	base, err := url.Parse(env.URL)
	if err != nil {
		t.Fatalf("parse %s: %v", env.URL, err)
	}

	body := p.finishBody(t, webauthntest.For(p.begin(t)), "")
	before := copyJar(t, p.browser.Jar, base)

	p.finish(t, body).want(t, "sign-in before the restart", http.StatusNoContent, "")

	// The read of the records stops the binary server and starts it again.
	env.ServerRecords(t.Context(), t)

	replay := newPasskeySignInClient(t, env, p.auth, p.cred)
	replay.browser.Jar = before
	replay.finish(t, body).want(t, "replay on a new server process", http.StatusUnauthorized, "mfa.sign-in-failed")
	replay.send(t, http.MethodGet, "/api/server/session", "", asBrowser("")).
		want(t, "session after the replay", http.StatusUnauthorized, "auth.unauthenticated")
}
