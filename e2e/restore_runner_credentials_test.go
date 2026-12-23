//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// TestRestoreRunnerCredentials restores a backup after a runner was retired, a
// join token was revoked and a join token was used. It does this with a caller
// that keeps the access tables and with one that replaces them.
func TestRestoreRunnerCredentials(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		for _, replace := range []bool{false, true} {
			name := string(store) + "/keep the access tables"
			if replace {
				name = string(store) + "/replace the access tables"
			}

			t.Run(name, func(t *testing.T) {
				t.Parallel()

				if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
					t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
				}

				restoreRunnerCredentials(t, store, replace)
			})
		}
	}
}

type joinTokenDoc struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

func restoreRunnerCredentials(t *testing.T, store e2e.Store, replace bool) {
	t.Helper()

	ctx := t.Context()

	env := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), store)
	if env.InProcess() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	retired := runnerApplyPool(ctx, t, env)
	pools := "/api/dustpan/v1/namespaces/" + e2e.Namespace

	victim := makeVictimToken(ctx, t, env)
	secret := env.TokenA()
	if !replace {
		secret = makeOperatorToken(ctx, t, env, "operator")
	}

	call := func(method, path, body string, want int) string {
		t.Helper()

		status, answer, err := env.ServerAPIStatus(ctx, method, path, body)
		if err != nil || status != want {
			t.Fatalf("%s %s = %d, %v: %s; want %d", method, path, status, err, answer, want)
		}

		return answer
	}
	issue := func() joinTokenDoc {
		t.Helper()

		var doc joinTokenDoc
		if err := json.Unmarshal([]byte(call(http.MethodPost, pools+"/runner-pools/"+jobsPool+"/join-tokens", "",
			http.StatusCreated)), &doc); err != nil || doc.Token == "" {
			t.Fatalf("join token: %v", err)
		}

		return doc
	}
	var pool struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodGet, pools+"/runner-pools/"+jobsPool, "", http.StatusOK)),
		&pool); err != nil || pool.ID == "" {
		t.Fatalf("pool: %v", err)
	}
	join := func(name, token string) (*e2e.FakeRunner, int, string) {
		t.Helper()

		rn, resp := env.TryJoin(ctx, t, e2e.RunnerJoin{
			Namespace: e2e.Namespace, Pool: pool.ID, Name: name, Labels: nil, Isolation: "",
		}, token)

		return rn, resp.Status, string(resp.Body)
	}
	probe := func(when string, revoked, used joinTokenDoc) {
		t.Helper()

		poll := retired.PollResponse(ctx, t)
		_, r, rb := join("revoked-"+when, revoked.Token)
		_, u, ub := join("used-"+when, used.Token)
		t.Logf("PROBE %s: poll of the retired runner = %d %s", when, poll.Status, poll.Body)
		t.Logf("PROBE %s: join with the revoked token = %d %s", when, r, rb)
		t.Logf("PROBE %s: join with the used token = %d %s", when, u, ub)
	}

	revoked, used, revoked2, used2 := issue(), issue(), issue(), issue()

	backupID := haStartBackup(ctx, t, env)
	waitBackupSucceeded(ctx, t, env, backupID)

	revokeToken(ctx, t, env, victim.ID)
	call(http.MethodPost, pools+"/runners/"+retired.ID()+"/retire", "", http.StatusNoContent)

	for i, tok := range []joinTokenDoc{revoked, revoked2} {
		_ = i
		call(http.MethodPost, pools+"/runner-pools/"+jobsPool+"/join-tokens/"+tok.ID+"/revoke", "", http.StatusNoContent)
	}

	for i, tok := range []joinTokenDoc{used, used2} {
		if rn, status, body := join("later-"+string(rune('a'+i)), tok.Token); rn == nil {
			t.Fatalf("join before the restore = %d %s", status, body)
		}
	}

	probe("before", revoked, used)

	call(http.MethodPost, "/api/dustpan/v1/maintenance/enter", `{"force":true}`, http.StatusOK)
	probe("stay", revoked, used)
	waitRestoreSucceeded(ctx, t, env, startRestoreAs(ctx, t, env, secret, backupID))

	t.Logf("PROBE maintenance after the restore: %s", call(http.MethodGet, "/api/dustpan/v1/maintenance", "", http.StatusOK))
	probe("restored-in-stay", revoked, used)

	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/dustpan/v1/maintenance/leave", "")
	t.Logf("PROBE leave = %d %v %s", status, err, answer)

	start := time.Now()
	for time.Since(start) < time.Minute && retired.PollResponse(ctx, t).Status == http.StatusServiceUnavailable {
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("PROBE the maintenance answers ended after %s", time.Since(start))

	probe("after", revoked2, used2)

	if replace {
		checkTokenActive(ctx, t, env, victim.ID)
	} else {
		checkTokenRevoked(ctx, t, env, victim.ID)
	}

	job := startsAJob(ctx, t, env)
	poll := retired.PollResponse(ctx, t)
	t.Logf("PROBE job %s: poll = %d %.200s", job.ID, poll.Status, poll.Body)
	t.Logf("PROBE runners: %s", call(http.MethodGet, pools+"/runner-pools/"+jobsPool+"/runners", "", http.StatusOK))
	t.Logf("PROBE audit: %s", retireEntries(ctx, t, env))
}

func retireEntries(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	_, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/audit/entries?organization="+e2e.Namespace+"&pageSize=100", "")
	if err != nil {
		t.Fatal(err)
	}

	return body
}
