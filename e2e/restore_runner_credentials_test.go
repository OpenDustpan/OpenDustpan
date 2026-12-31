//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// TestRestoreRunnerCredentials restores a backup after a runner was retired, a
// join token was revoked, another one was used and a runner key was replaced.
// The restore must bring none of them back. The test does this with a caller
// that keeps the access tables and with one that replaces them, because each
// restore takes the runners and the join tokens from the backup.
func TestRestoreRunnerCredentials(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store)+"/keep the access tables", func(t *testing.T) {
			t.Parallel()

			r := newRunnerRestore(t, store)
			victim := makeVictimToken(t.Context(), t, r.env)
			r.run(t, makeOperatorToken(t.Context(), t, r.env, "operator"), victim.ID)
			checkTokenRevoked(t.Context(), t, r.env, victim.ID)
		})
		t.Run(string(store)+"/replace the access tables", func(t *testing.T) {
			t.Parallel()

			r := newRunnerRestore(t, store)
			victim := makeVictimToken(t.Context(), t, r.env)
			r.run(t, r.env.TokenA(), victim.ID)
			// The witness that this restore replaced the access tables.
			checkTokenActive(t.Context(), t, r.env, victim.ID)
		})
	}
}

// runnerRestore is one restore of an installation with one pool. retired and
// rotated are the runners that joined before the backup. The test retires the
// first one after it, and replaces the key of the second one.
type runnerRestore struct {
	env              *e2e.Env
	retired, rotated *e2e.FakeRunner
	pool             string
}

// joinTokenDoc is the answer of the create of a join token.
type joinTokenDoc struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

func newRunnerRestore(t *testing.T, store e2e.Store) *runnerRestore {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()

	env := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), store)
	if env.InProcess() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	r := &runnerRestore{env: env, retired: runnerApplyPool(ctx, t, env), rotated: nil, pool: ""}

	var pool struct {
		ID string `json:"id"`
	}

	answer := r.call(t, http.MethodGet, "/runner-pools/"+jobsPool, http.StatusOK)
	if err := json.Unmarshal([]byte(answer), &pool); err != nil || pool.ID == "" {
		t.Fatalf("decode the pool %s: %v", answer, err)
	}

	r.pool = pool.ID
	r.rotated = env.JoinFakeRunner(ctx, t, e2e.Namespace, pool.ID, "rotated")

	return r
}

// run ends the credentials after a backup and restores that backup with the
// token secret, in a stay in maintenance mode, as the guide says. It revokes
// the access token victim too, which tells the two kinds of restore apart.
func (r *runnerRestore) run(t *testing.T, secret, victim string) {
	t.Helper()

	ctx := t.Context()
	open, revoked, used := r.issue(t), r.issue(t), r.issue(t)
	stranger := makeStrangerToken(ctx, t, r.env)

	backupID := haStartBackup(ctx, t, r.env)
	waitBackupSucceeded(ctx, t, r.env, backupID)

	revokeToken(ctx, t, r.env, victim)
	r.call(t, http.MethodPost, "/runners/"+r.retired.ID()+"/retire", http.StatusNoContent)
	r.call(t, http.MethodPost, "/runner-pools/"+jobsPool+"/join-tokens/"+revoked.ID+"/revoke", http.StatusNoContent)
	r.join(t, "used-once", used, http.StatusOK)

	renewed := r.rotated.Rotate(ctx, t)
	r.refusals(t, revoked, used)
	r.maintenance(t, "enter")

	restoreID := startRestoreAs(ctx, t, r.env, secret, backupID)
	waitRestoreSucceeded(ctx, t, r.env, restoreID)
	r.checkCounts(t, restoreID)

	r.checkLists(t, stranger, open, revoked, used)
	r.maintenance(t, "leave")
	r.waitServing(t)
	r.refusals(t, revoked, used)

	if poll := renewed.PollResponse(ctx, t); poll.Status != http.StatusNoContent {
		t.Errorf("poll with the new key = %d %s, want 204", poll.Status, poll.Body)
	}

	// A token that nobody used or revoked still works, so the restore did not
	// end every token. The retired runner gets no job.
	r.join(t, "open-token", open, http.StatusOK)

	job := startsAJob(ctx, t, r.env)
	r.refusals(t, revoked, used)

	if work := renewed.Poll(ctx, t, pollWait); work == nil || work.Job != job.ID {
		t.Fatalf("poll of an active runner = %+v, want the job %s", work, job.ID)
	}
}

// makeStrangerToken returns the token of a person with no grant.
func makeStrangerToken(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	var stranger e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("stranger") + `","kind":"person"}`,
		http.StatusCreated,
	}, &stranger)

	return env.PersonalToken(ctx, t, stranger.ID, "stranger").Secret
}

// checkLists reads the three lists that the clean-up of the guide needs, after
// the restore and before the stay ends. The administrator gets each one, with
// no secret of a join token. A caller with no token and a person with no
// grant get none.
func (r *runnerRestore) checkLists(t *testing.T, stranger string, tokens ...joinTokenDoc) {
	t.Helper()

	for _, list := range []string{"", "/" + jobsPool + "/runners", "/" + jobsPool + "/join-tokens"} {
		answer := r.call(t, http.MethodGet, "/runner-pools"+list, http.StatusOK)

		for _, token := range tokens {
			if strings.Contains(answer, token.Token) {
				t.Errorf("the list %q shows the secret of the join token %s", list, token.ID)
			}
		}

		for secret, want := range map[string]int{"": http.StatusUnauthorized, stranger: http.StatusNotFound} {
			status, body, err := r.env.ServerAPIStatusAs(t.Context(), secret, http.MethodGet,
				"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/runner-pools"+list, "")
			if err != nil || status != want {
				t.Errorf("list %q of a caller with no access = %d, %v: %s; want %d", list, status, err, body, want)
			}
		}
	}
}

// checkCounts fails the test unless the answer of the restore counts what it
// kept ended.
func (r *runnerRestore) checkCounts(t *testing.T, restoreID string) {
	t.Helper()

	status, answer, err := r.env.ServerAPIStatus(t.Context(), http.MethodGet, "/api/dustpan/v1/restores/"+restoreID, "")
	want := `"runners":{"retiredRunners":1,"keptRunnerKeys":1,"drainingRunners":0,"endedJoinTokens":2,"activeRunners":0,"openJoinTokens":0}`

	if err != nil || status != http.StatusOK || !strings.Contains(answer, want) {
		t.Errorf("restore %s = %d, %v: %s; want %s", restoreID, status, err, answer, want)
	}
}

// refusals fails the test unless the server refuses the retired runner, the
// old key of the other runner and a join with each of the two ended tokens.
func (r *runnerRestore) refusals(t *testing.T, revoked, used joinTokenDoc) {
	t.Helper()

	poll := r.retired.PollResponse(t.Context(), t)
	if poll.Status != http.StatusForbidden || !strings.Contains(string(poll.Body), `"retired"`) {
		t.Errorf("poll of the retired runner = %d %s, want 403 retired", poll.Status, poll.Body)
	}

	if old := r.rotated.PollResponse(t.Context(), t); old.Status != http.StatusUnauthorized {
		t.Errorf("poll with the replaced key = %d %s, want 401", old.Status, old.Body)
	}

	r.join(t, "revoked-token", revoked, http.StatusUnauthorized)
	r.join(t, "used-token", used, http.StatusUnauthorized)
}

// join joins a runner with the token and wants the status.
func (r *runnerRestore) join(t *testing.T, name string, token joinTokenDoc, want int) {
	t.Helper()

	_, resp := r.env.TryJoin(t.Context(), t, e2e.RunnerJoin{
		Namespace: e2e.Namespace, Pool: r.pool, Name: name, Labels: nil, Isolation: "",
	}, token.Token)
	if resp.Status != want {
		t.Errorf("join of %s = %d %s, want %d", name, resp.Status, resp.Body, want)
	}
}

// issue makes a join token of the pool.
func (r *runnerRestore) issue(t *testing.T) joinTokenDoc {
	t.Helper()

	var doc joinTokenDoc

	answer := r.call(t, http.MethodPost, "/runner-pools/"+jobsPool+"/join-tokens", http.StatusCreated)
	if err := json.Unmarshal([]byte(answer), &doc); err != nil || doc.Token == "" {
		t.Fatalf("decode the join token: %v", err)
	}

	return doc
}

// maintenance enters or leaves maintenance mode.
func (r *runnerRestore) maintenance(t *testing.T, change string) {
	t.Helper()

	status, answer, err := r.env.ServerAPIStatus(
		t.Context(),
		http.MethodPost,
		"/api/dustpan/v1/maintenance/"+change,
		"{}",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("%s maintenance mode = %d, %v: %s; want 200", change, status, err, answer)
	}
}

// call sends a request to a route of the namespace and wants the status.
func (r *runnerRestore) call(t *testing.T, method, path string, want int) string {
	t.Helper()

	status, answer, err := r.env.ServerAPIStatus(t.Context(), method,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+path, "")
	if err != nil || status != want {
		t.Fatalf("%s %s = %d, %v: %s; want %d", method, path, status, err, answer, want)
	}

	return answer
}

// waitServing waits until the server answers a runner again. A server reads
// the end of maintenance mode a short time after the leave.
func (r *runnerRestore) waitServing(t *testing.T) {
	t.Helper()

	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()

	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()

	for r.retired.PollResponse(t.Context(), t).Status == http.StatusServiceUnavailable {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("the server still answers 503 one minute after the leave")
		}
	}
}
