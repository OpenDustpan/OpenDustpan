//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// errPoolWithoutID is the error of a pool answer that has no ID.
var errPoolWithoutID = errors.New("the pool answer has no ID")

// clockSkew is how far the test moves the clock of the server. It is more than
// the ProofWindow of the runner protocol, which is one minute.
const clockSkew = 5 * time.Minute

// TestFakeRunnerProofFollowsServerClock proves that the proof of a fake runner
// uses the clock of the server. The in-process server of NewEnvWithSignIn runs
// on a TestClock that stands still, and a slow runner of the CI needs more
// than a minute for a scenario. A proof that is signed with the real time is
// then more than the proof window from the clock of the server, and the poll
// fails with 401 bad-proof. After the clock moves five minutes, a poll must
// still answer 204.
func TestFakeRunnerProofFollowsServerClock(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			if !env.SharesClock() {
				t.Skip("the server runs on the real time: the binary server has no test clock")
			}

			ctx := t.Context()

			poolID := createClockPool(ctx, t, env)

			fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, poolID, "clock-runner")

			env.Clock(t).Advance(clockSkew)

			if work := fake.Poll(ctx, t, time.Second); work != nil {
				t.Fatalf("poll = job %s, want no work", work.Job)
			}
		})
	}
}

// createClockPool creates a runner pool through the API and returns its ID.
func createClockPool(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	var poolID string

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"clock","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			var pool struct {
				ID string `json:"id"`
			}

			if err := json.Unmarshal([]byte(body), &pool); err != nil {
				return fmt.Errorf("decode the pool answer: %w", err)
			}

			if pool.ID == "" {
				return fmt.Errorf("%w: %q", errPoolWithoutID, body)
			}

			poolID = pool.ID

			return nil
		},
	})

	return poolID
}

// TestFakeLauncherProofFollowsServerClock proves that the proof of a fake
// launcher uses the clock of the server, as the proof of a fake runner does.
// After the clock moves five minutes, the exchange of the handoff token for a
// job session must still answer 200. A proof that is signed with the real time is more than the proof
// window from the clock of the server, and the exchange answers 401 bad-proof.
//
// Removal test: sign the session of OpenSession with the real time, and the
// exchange fails with 401 bad-proof.
func TestFakeLauncherProofFollowsServerClock(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			if !env.SharesClock() {
				t.Skip("the server runs on the real time: the binary server has no test clock")
			}

			ctx := t.Context()
			runner := runnerApplyPool(ctx, t, env)

			env.Clock(t).Advance(clockSkew)

			// The claim opens the job session: its exchange is signed with the
			// session client of the fake launcher.
			if run := runnerApplyClaim(ctx, t, env, runner, "launcher-proof-clock"); run.launcher.ID == "" {
				t.Fatal("the launcher has no session")
			}
		})
	}
}
