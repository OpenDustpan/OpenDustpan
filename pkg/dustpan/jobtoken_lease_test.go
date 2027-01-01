package dustpan_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// startByLeaseJob creates an update at the route kind and starts it with the job
// token of job-1.
func (e gateEnv) startByLeaseJob(t *testing.T, kind string) gateUpdate {
	t.Helper()

	var created struct {
		UpdateID string `json:"updateID"`
	}

	status, body := e.send(t, e.token, pulumiReq(http.MethodPost, "/"+kind, `{}`))
	if err := json.Unmarshal([]byte(body), &created); err != nil || status != http.StatusOK {
		t.Fatalf("create %s = %d %s, %v", kind, status, body, err)
	}

	var started gateUpdateStarted

	// Each kind of update starts at the same route.
	status, body = e.send(t, e.token, pulumiReq(http.MethodPost, "/update/"+created.UpdateID, `{}`))
	if err := json.Unmarshal([]byte(body), &started); err != nil || status != http.StatusOK {
		t.Fatalf("start %s = %d %s, %v", kind, status, body, err)
	}

	return gateUpdate{id: created.UpdateID, lease: "update-token " + started.Token}
}

// leaseCalls returns valid requests with the lease of u: a renewal, a save and the end.
func leaseCalls(u gateUpdate) []authRequest {
	path := webProd + "/update/" + u.id

	return []authRequest{
		{method: http.MethodPost, path: path + "/renew_lease", auth: u.lease, body: `{"token":"","duration":300}`},
		{method: http.MethodPatch, path: path + "/checkpoint", auth: u.lease, body: checkpointSaves()[0].body},
		{method: http.MethodPost, path: path + "/complete", auth: u.lease, body: `{"status":"succeeded"}`},
	}
}

// TestTheLeaseOfAPulumiUpdateEndsWithItsJob proves that the lease of an update that a job
// started works while the job is live and until the grace of its cancel ends. After that,
// and after the end of the job, the lease renews nothing, saves nothing and ends nothing,
// and the refusals are in the audit log.
func TestTheLeaseOfAPulumiUpdateEndsWithItsJob(t *testing.T) {
	t.Parallel()

	end := func(state job.State) func(*testing.T, gateEnv) {
		return func(t *testing.T, e gateEnv) {
			t.Helper()

			e.jobs.update(t, "job-1", func(j *job.Job) { j.State, j.StateChangedAt = state, e.now })
		}
	}

	cancel := func(age time.Duration) func(*testing.T, gateEnv) {
		return func(t *testing.T, e gateEnv) {
			t.Helper()
			e.cancelJob(t, age)
		}
	}

	for _, tc := range []struct {
		name string
		move func(t *testing.T, e gateEnv)
		want int
	}{
		{"live", func(*testing.T, gateEnv) {}, http.StatusOK},
		{"canceling", cancel(0), http.StatusOK},
		{"the end of the grace", cancel(runner.SessionCancelBound), http.StatusOK},
		{"after the grace", cancel(runner.SessionCancelBound + time.Second), http.StatusForbidden},
		{"canceled", end(job.StateCanceled), http.StatusForbidden},
		{"failed", end(job.StateFailed), http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.bindJobToStack(t)
			e.setApplyPhase(t, "job-1")

			u := e.startByLeaseJob(t, "update")
			before, denied := stackState(t, e.f), e.denied(t)

			tc.move(t, e)

			for _, r := range leaseCalls(u) {
				if status, body := doWithAuth(t, e.f, r); status != tc.want {
					t.Errorf("%s %s = %d %s, want %d", r.method, r.path, status, body, tc.want)
				}
			}

			refused := tc.want != http.StatusOK
			if changed := stackState(t, e.f) != before; changed == refused {
				t.Errorf("the state changed = %t, want %t", changed, !refused)
			}

			if audited := e.denied(t) > denied; audited != refused {
				t.Errorf("a denied entry = %t, want %t", audited, refused)
			}
		})
	}
}

// TestTheLeaseOfAPreviewEndsWithItsJob proves the same for the preview of a plan phase.
func TestTheLeaseOfAPreviewEndsWithItsJob(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setPhase(t, "job-1", 0)

	u := e.startByLeaseJob(t, "preview")
	renew, end := leaseCalls(u)[0], leaseCalls(u)[2]

	if status, body := doWithAuth(t, e.f, renew); status != http.StatusOK {
		t.Fatalf("renewal of a live job = %d %s, want 200", status, body)
	}

	e.jobs.update(t, "job-1", func(j *job.Job) { j.State, j.StateChangedAt = job.StateCanceled, e.now })

	for _, r := range []authRequest{renew, end} {
		if status, body := doWithAuth(t, e.f, r); status != http.StatusForbidden {
			t.Errorf("%s after the end of the job = %d %s, want 403", r.path, status, body)
		}
	}
}
