//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestRunnerPollSkipMetric(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	if e2e.UseBinaryServer() {
		t.Skip("this scenario uses one in-process server with a test clock")
	}

	for _, store := range stores {
		for _, tc := range []struct{ matching, delta int }{{10, 0}, {64, 0}, {70, 6}} {
			t.Run(fmt.Sprintf("%s/%d", store, tc.matching), func(t *testing.T) {
				t.Parallel()

				// Each counter belongs to one server. A fresh queue also keeps
				// the result independent of the expiry of a previous claim.
				env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
				checkRunnerPollSkips(t, env, tc.matching, tc.delta)
			})
		}
	}
}

func checkRunnerPollSkips(t *testing.T, env *e2e.Env, matching, want int) {
	t.Helper()

	pool := makeLoopPool(t, env)
	runner := env.JoinFakeRunner(t.Context(), t, e2e.Namespace, pool, "poll-counter")

	// Spread the jobs over eight workspaces to stay below the limit of
	// open jobs per workspace. makeLoopPool creates the first workspace.
	units := []string{loopUnit}
	for i := 1; i < 8; i++ {
		name := "poll-" + strconv.Itoa(i)
		status, _, err := env.TFEStatusA(t.Context(), http.MethodPost,
			"/api/v2/organizations/"+e2e.Namespace+"/workspaces",
			fmt.Sprintf(`{"data":{"type":"workspaces","attributes":{"name":%q}}}`, name))
		if err != nil || status != http.StatusCreated {
			t.Fatalf("create workspace %d returned %d, want 201", i, status)
		}
		units = append(units, name)
	}

	pending := make(map[string]bool, matching)
	for i := range matching {
		id := startPollJob(t, env, pool, units[i%len(units)])
		if pending[id] {
			t.Fatal("the server returned a duplicate job")
		}
		pending[id] = true
	}

	before := runnerPollSkips(t, env)
	if before != 0 {
		t.Fatalf("poll skips before the first poll = %d, want 0", before)
	}

	work := runner.Poll(t.Context(), t, 0)
	if work == nil || !pending[work.Job] {
		t.Fatal("the poll did not return a pending job")
	}

	if delta := runnerPollSkips(t, env) - before; delta != want {
		t.Fatalf("poll with %d matching jobs added %d skips, want %d", matching, delta, want)
	}
}

func startPollJob(t *testing.T, env *e2e.Env, pool, unit string) string {
	t.Helper()

	body := fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,`+
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"e2e"}`, unit, loopPool)
	status, raw, err := env.APIStatus(t.Context(), http.MethodPost, jobsRoute, body)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("start plan returned %d, want 201", status)
	}

	var doc jobDoc
	if json.Unmarshal([]byte(raw), &doc) != nil || doc.ID == "" || doc.State != "dispatched" || doc.PoolID != pool {
		t.Fatal("the server did not dispatch the plan to the runner pool")
	}

	return doc.ID
}

func runnerPollSkips(t *testing.T, env *e2e.Env) int {
	t.Helper()

	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodGet, "/api/server/metrics", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read server metrics returned %d, want 200", status)
	}

	const name = "dustpan_runner_poll_skipped_jobs_total"
	value := -1
	for line := range strings.SplitSeq(body, "\n") {
		if !strings.HasPrefix(line, name) {
			continue
		}
		raw, ok := strings.CutPrefix(line, name+" ")
		if !ok || value != -1 {
			t.Fatal("want one poll skip sample without labels")
		}
		value, err = strconv.Atoi(raw)
		if err != nil || value < 0 {
			t.Fatal("invalid poll skip count")
		}
	}
	if value == -1 {
		t.Fatal("missing poll skip count")
	}

	return value
}
